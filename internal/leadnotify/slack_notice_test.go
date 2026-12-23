package leadnotify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSlackNotifier_SendNotice(t *testing.T) {
	var got map[string]any
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode: %v", err)
		}
		w.WriteHeader(status)
	}))
	defer server.Close()
	n := NewSlackNotifier(server.URL, "")

	if err := n.SendNotice(context.Background(), "scoring failed: <html> & more"); err != nil {
		t.Fatalf("SendNotice: %v", err)
	}
	if got["text"] != "scoring failed: &lt;html&gt; &amp; more" {
		t.Fatalf("text = %q, want Slack-escaped text", got["text"])
	}

	status = http.StatusForbidden
	if err := n.SendNotice(context.Background(), "again"); err == nil {
		t.Fatal("want an error for a rejected webhook")
	}
}
