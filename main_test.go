package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"
)

func TestAssessDeadlineDecision(t *testing.T) {
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		deadline time.Time
		want     string
	}{
		{"future deadline", now.Add(24 * time.Hour), "on_track"},
		{"deadline reached", now, "deadline_passed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := assess(now, Event{CourseID: "math-101", LearnerID: "learner-7", Deadline: tc.deadline})
			if got.Status != tc.want {
				t.Fatalf("status = %q, want %q", got.Status, tc.want)
			}
		})
	}
}

func TestSignatureValidation(t *testing.T) {
	body := []byte(`{"course_id":"math-101","learner_id":"learner-7"}`)
	if !signatureValid(body, "sha256="+hexDigest(body, "secret"), "secret") {
		t.Fatal("valid signature rejected")
	}
}

func hexDigest(body []byte, secret string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}
