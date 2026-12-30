package client_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestHostedUnreadCommentsWire(t *testing.T) {
	const attempt = "review_attempt_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const raw = `{"status":"couldnt_read","attempt_id":"` + attempt + `","attempt_revision":2,"operation_id":"op","pull_number":3,"round":1,"head_sha":"cccccccccccccccccccccccccccccccccccccccc","released":false,"comments":[{"kind":"inline","comment_id":4,"path":"a.go","line":5,"created_at":"2025-01-01T00:00:00Z","body":" raw\n "}],"comments_omitted":1,"next_action":"read"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/projects/project-one/reviews/attempts/"+attempt+"/unread-comments" {
			t.Error(r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(raw))
	}))
	defer server.Close()
	got, err := newClient(t, server).HostedUnreadComments(t.Context(), attempt)
	if err != nil || len(got.Comments) != 1 || got.Comments[0].Body != " raw\n " {
		t.Fatal(got, err)
	}
	if encoded, err := json.Marshal(got); err != nil || string(encoded) != raw {
		t.Fatal(string(encoded), err)
	}
}

func TestHostedUnreadEscapedCommentsFitClient(t *testing.T) {
	id := "review_attempt_" + strings.Repeat("a", 32)
	body := strings.Repeat("<a>&", 16<<10)
	value := client.HostedUnreadComments{Status: "couldnt_read", AttemptID: id}
	for i := range 16 {
		value.Comments = append(value.Comments, client.HostedUnreadComment{Kind: "inline", CommentID: int64(i + 1), Body: body})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		write(w, 200, value)
	}))
	defer server.Close()
	got, err := newClient(t, server).HostedUnreadComments(t.Context(), id)
	if err != nil || len(got.Comments) != len(value.Comments) || got.Comments[15].Body != body {
		t.Fatalf("comments=%d err=%v", len(got.Comments), err)
	}
}
