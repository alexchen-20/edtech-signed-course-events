package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

type envelope struct {
	OK       bool            `json:"ok"`
	Data     json.RawMessage `json:"data"`
	Error    json.RawMessage `json:"error"`
	Metadata json.RawMessage `json:"metadata"`
}

type InfraiError struct {
	Status int
	Detail string
}

func (e *InfraiError) Error() string {
	return fmt.Sprintf("infrai request rejected (%d): %s", e.Status, e.Detail)
}

type Client struct {
	baseURL, key string
	httpClient   *http.Client
}

func NewClient(baseURL, key string) *Client {
	return &Client{strings.TrimRight(baseURL, "/"), key, &http.Client{Timeout: 10 * time.Second}}
}

// The call sites model infrai.account.webhooks.register, infrai.account.webhooks.deliveries,
// infrai.queue.create, infrai.queue.publish, infrai.queue.consume, and infrai.queue.ack.

func (c *Client) call(method, path string, body any, out any) error {
	var requestBody []byte
	if body != nil {
		var err error
		requestBody, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	for attempt := 0; attempt < 4; attempt++ {
		var payload io.Reader
		if requestBody != nil {
			payload = strings.NewReader(string(requestBody))
		}
		req, err := http.NewRequest(method, c.baseURL+path, payload)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+c.key)
		req.Header.Set("Content-Type", "application/json")
		res, err := c.httpClient.Do(req)
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(res.Body)
		res.Body.Close()
		if readErr != nil {
			return readErr
		}
		var env envelope
		if err := json.Unmarshal(data, &env); err != nil {
			return fmt.Errorf("decode envelope: %w", err)
		}
		if res.StatusCode == http.StatusTooManyRequests && attempt < 3 {
			delay := time.Duration(1<<attempt) * time.Second
			if n, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && n > 0 {
				delay = time.Duration(n) * time.Second
			}
			time.Sleep(delay)
			continue
		}
		if !env.OK {
			return &InfraiError{res.StatusCode, string(env.Error)}
		}
		if res.StatusCode >= 500 {
			return fmt.Errorf("remote service status %d", res.StatusCode)
		}
		if out != nil && len(env.Data) > 0 {
			return json.Unmarshal(env.Data, out)
		}
		return nil
	}
	return errors.New("request retry budget exhausted")
}

type webhookResponse struct {
	WebhookID string `json:"webhook_id"`
}

func (c *Client) RegisterWebhook(webhookURL string, secret string) (string, error) {
	var out webhookResponse
	request := map[string]interface{}{
		"url":    webhookURL,
		"events": []string{"account.updated"},
		"secret": secret,
	}
	err := c.call("POST", "/v1/account/webhooks/register", request, &out)
	if err != nil {
		return "", err
	}
	if out.WebhookID == "" {
		return "", errors.New("registration returned no webhook_id")
	}
	return out.WebhookID, nil
}
func (c *Client) Deliveries(id string) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.call("GET", "/v1/account/webhooks/deliveries/"+id, nil, &out)
	return out, err
}
func (c *Client) CreateQueue(name, dlq string) error {
	return c.call("POST", "/v1/queue/create", map[string]any{"name": name, "dead_letter_queue": dlq, "max_retries": 3}, nil)
}
func (c *Client) Publish(queue string, event Event) error {
	return c.call("POST", "/v1/queue/publish", map[string]any{"queue": queue, "payload": event}, nil)
}
func (c *Client) Consume(queue string) ([]struct {
	MessageID string `json:"message_id"`
	Payload   Event  `json:"payload"`
}, error) {
	var out struct {
		Items []struct {
			MessageID string `json:"message_id"`
			Payload   Event  `json:"payload"`
		} `json:"items"`
	}
	err := c.call("POST", "/v1/queue/consume", map[string]any{"queue": queue, "max_messages": 10, "visibility_timeout": 30}, &out)
	return out.Items, err
}
func (c *Client) Ack(queue, messageID string) error {
	return c.call("POST", "/v1/queue/ack", map[string]any{"queue": queue, "message_id": messageID}, nil)
}

type Event struct {
	LearnerID string    `json:"learner_id"`
	CourseID  string    `json:"course_id"`
	Deadline  time.Time `json:"deadline"`
}
type decision struct {
	CourseID, LearnerID string
	Status              string
}

func assess(now time.Time, event Event) decision {
	status := "on_track"
	if !event.Deadline.After(now) {
		status = "deadline_passed"
	}
	return decision{event.CourseID, event.LearnerID, status}
}
func signatureValid(body []byte, provided, secret string) bool {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	got := strings.TrimPrefix(provided, "sha256=")
	a, e1 := hex.DecodeString(expected)
	b, e2 := hex.DecodeString(got)
	return e1 == nil && e2 == nil && hmac.Equal(a, b)
}

func webhookHandler(secret string, publish func(Event) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !signatureValid(body, r.Header.Get("X-Infrai-Signature"), secret) {
			http.Error(w, "signature rejected", http.StatusUnauthorized)
			return
		}
		var event Event
		if err := json.Unmarshal(body, &event); err != nil {
			http.Error(w, "invalid event", http.StatusBadRequest)
			return
		}
		if err := publish(event); err != nil {
			http.Error(w, "queue unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
}

func main() {
	key := os.Getenv("INFRAI_API_KEY")
	secret := os.Getenv("WEBHOOK_SECRET")
	webhookURL := os.Getenv("WEBHOOK_URL")
	if key == "" || secret == "" || webhookURL == "" {
		log.Fatal("INFRAI_API_KEY, WEBHOOK_SECRET, and WEBHOOK_URL are required")
	}
	client := NewClient("https://api.infrai.cc", key)
	queue := "edtech-course-events"
	dlq := "edtech-course-events-dlq"
	if err := client.call("POST", "/v1/queue/create", map[string]any{"name": dlq}, nil); err != nil {
		log.Fatal(err)
	}
	if err := client.CreateQueue(queue, dlq); err != nil {
		log.Fatal(err)
	}
	webhookID, err := client.RegisterWebhook(webhookURL, secret)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := client.Deliveries(webhookID); err != nil {
		log.Fatal(err)
	}
	go func() {
		for {
			items, err := client.Consume(queue)
			if err != nil {
				log.Print(err)
				time.Sleep(time.Second)
				continue
			}
			for _, item := range items {
				log.Printf("learner report: %+v", assess(time.Now(), item.Payload))
				if err := client.Ack(queue, item.MessageID); err != nil {
					log.Print(err)
				}
			}
		}
	}()
	log.Printf("listening on :8080; assessment example: %+v", assess(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Event{CourseID: "math-101", LearnerID: "learner-7", Deadline: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)}))
	http.Handle("/events", webhookHandler(secret, func(e Event) error { return client.Publish(queue, e) }))
	log.Fatal(http.ListenAndServe(":8080", nil))
}
