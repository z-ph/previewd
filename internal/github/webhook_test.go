package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"testing"
)

var secret = []byte("s3cret")

func sign(body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func header(event, sig string) http.Header {
	h := http.Header{}
	h.Set("X-GitHub-Event", event)
	h.Set("X-GitHub-Delivery", "d-1")
	if sig != "" {
		h.Set("X-Hub-Signature-256", sig)
	}
	return h
}

const labeled = `{
  "action": "labeled",
  "label": {"name": "preview"},
  "repository": {"name": "app", "owner": {"login": "acme"}},
  "sender": {"login": "alice", "type": "User"},
  "pull_request": {
    "number": 7, "state": "open",
    "head": {"sha": "abc", "repo": {"name": "app", "owner": {"login": "mallory"}}},
    "labels": [{"name": "preview"}]
  }
}`

func TestParseWebhook(t *testing.T) {
	body := []byte(labeled)
	ev, ok, err := ParseWebhook(header("pull_request", sign(body)), body, secret)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if ev.DeliveryID != "d-1" || ev.Action != "labeled" || ev.Label != "preview" ||
		ev.Sender != "alice" || !ev.SenderIsUser ||
		ev.PR.Ref.String() != "acme/app#7" || ev.PR.HeadSHA != "abc" || !ev.PR.FromFork() || !ev.PR.Wanted("preview") {
		t.Fatalf("event %+v", ev)
	}
}

func TestParseWebhookSenderIsNotUser(t *testing.T) {
	const user = `"sender": {"login": "alice", "type": "User"},`
	for name, sender := range map[string]string{
		"bot":     `"sender": {"login": "labeler[bot]", "type": "Bot"},`,
		"missing": "",
	} {
		body := []byte(strings.Replace(labeled, user, sender, 1))
		ev, ok, err := ParseWebhook(header("pull_request", sign(body)), body, secret)
		if err != nil || !ok {
			t.Fatalf("%s: ok=%v err=%v", name, ok, err)
		}
		if ev.SenderIsUser {
			t.Errorf("%s: counted as a user", name)
		}
	}
}

func TestParseWebhookIgnoresOtherEvents(t *testing.T) {
	body := []byte(`{"zen":"hi"}`)
	if _, ok, err := ParseWebhook(header("ping", sign(body)), body, secret); ok || err != nil {
		t.Fatalf("ping: ok=%v err=%v", ok, err)
	}
}

func TestParseWebhookRejects(t *testing.T) {
	body := []byte(labeled)
	sha1sig := "sha1=0000000000000000000000000000000000000000"
	tests := map[string]struct {
		h      http.Header
		body   []byte
		secret []byte
		sig    bool
	}{
		"no signature":    {header("pull_request", ""), body, secret, true},
		"sha1 signature":  {header("pull_request", sha1sig), body, secret, true},
		"wrong signature": {header("pull_request", sign([]byte("other"))), body, secret, true},
		"garbage":         {header("pull_request", "sha256=zz"), body, secret, true},
		"no secret":       {header("pull_request", sign(body)), body, nil, false},
		"bad json":        {header("pull_request", sign([]byte("{"))), []byte("{"), secret, false},
		"no pull_request": {header("pull_request", sign([]byte(`{"action":"x"}`))), []byte(`{"action":"x"}`), secret, false},
	}
	for name, tt := range tests {
		_, ok, err := ParseWebhook(tt.h, tt.body, tt.secret)
		if err == nil || ok {
			t.Errorf("%s: ok=%v err=%v", name, ok, err)
		}
		if tt.sig != errors.Is(err, ErrSignature) {
			t.Errorf("%s: err %v, signature error = %v", name, err, tt.sig)
		}
	}
}
