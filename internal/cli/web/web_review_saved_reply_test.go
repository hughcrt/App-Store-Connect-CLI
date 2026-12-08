package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestWebReviewReplyWithSavedDraft(t *testing.T) {
	const (
		draftPath         = "/iris/v1/resolutionCenterThreads/thread-1/resolutionCenterDraftMessage"
		sendPath          = "/iris/v1/resolutionCenterMessages"
		messagesPath      = "/iris/v1/resolutionCenterThreads/thread-1/resolutionCenterMessages"
		draft             = `{"data":{"type":"resolutionCenterDraftMessages","id":"draft-1","attributes":{"messageBody":"Example"},"relationships":{"resolutionCenterMessageAttachments":{"data":[{"type":"resolutionCenterMessageAttachments","id":"file-1"}]}}},"included":[{"type":"resolutionCenterMessageAttachments","id":"file-1","attributes":{"fileName":"example.png","downloadUrl":"https://storage.example/file","assetDeliveryState":"AVAILABLE"}}]}`
		sent              = `{"data":{"type":"resolutionCenterMessages","id":"sent-1"}}`
		withAttachment    = `{"data":[{"type":"resolutionCenterMessages","id":"sent-1","relationships":{"resolutionCenterMessageAttachments":{"data":[{"type":"resolutionCenterMessageAttachments","id":"file-1"}]}}}]}`
		missingAttachment = `{"data":[{"type":"resolutionCenterMessages","id":"sent-1"}]}`
	)
	for _, test := range []struct {
		name, id, draft, messages, wantError string
	}{
		{"verified", "draft-1", draft, withAttachment, ""},
		{"wrong draft", "draft-other", draft, "", "draft-other"},
		{"blank draft", "draft-1", strings.Replace(draft, "Example", " ", 1), "", "add a message"},
		{"no draft", "draft-1", `{"data":null}`, "", "draft-1"},
		{"attachment processing", "draft-1", strings.Replace(draft, "https://storage.example/file", "", 1), "", "file-1"},
		{"sent attachment absent", "draft-1", draft, missingAttachment, "do not retry"},
	} {
		t.Run(test.name, func(t *testing.T) {
			responses := []webReviewDraftHTTPResponse{{method: http.MethodGet, path: draftPath, status: 200, body: test.draft}}
			if test.messages != "" {
				responses = append(responses, webReviewDraftHTTPResponse{method: http.MethodPost, path: sendPath, status: 201, body: sent}, webReviewDraftHTTPResponse{method: http.MethodGet, path: messagesPath, status: 200, body: test.messages})
			}
			requests := stubWebReviewDraftSequence(t, responses)
			d, out, _ := newWebTestDeps()
			cmd := newWebReviewReplyCommand(d)
			if cmd.FlagSet.Lookup("draft-id") == nil || cmd.FlagSet.Lookup("attachment") == nil {
				t.Fatal("reply needs --draft-id and --attachment")
			}
			if err := cmd.FlagSet.Parse([]string{"--thread-id", "thread-1", "--draft-id", test.id, "--confirm", "--output", "json"}); err != nil {
				t.Fatal(err)
			}
			err := cmd.Exec(context.Background(), nil)
			if len(*requests) != len(responses) {
				t.Fatalf("requests = %v, want %d", *requests, len(responses))
			}
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("error = %v, want %q", err, test.wantError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var receipt struct {
				AttachmentIDs []string `json:"attachmentIds"`
				Verified      bool     `json:"verified"`
			}
			if err := json.Unmarshal(out.Bytes(), &receipt); err != nil {
				t.Fatal(err)
			}
			if !receipt.Verified || len(receipt.AttachmentIDs) != 1 || receipt.AttachmentIDs[0] != "file-1" {
				t.Fatalf("receipt = %#v", receipt)
			}
		})
	}
}

func TestWebReviewReplyStagesFileBeforeSending(t *testing.T) {
	const (
		draftPath      = "/iris/v1/resolutionCenterThreads/thread-1/resolutionCenterDraftMessage"
		attachmentPath = "/iris/v1/resolutionCenterMessageAttachments"
		content        = "synthetic attachment"
	)
	t.Chdir(t.TempDir())
	if err := os.WriteFile("attachment.txt", []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	storage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil || string(b) != content || r.Method != http.MethodPut {
			t.Errorf("wrong file transfer: method=%s bytes=%q error=%v", r.Method, b, err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer storage.Close()
	original := http.DefaultTransport
	http.DefaultTransport = storage.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = original })
	reserve := fmt.Sprintf(`{"data":{"type":"resolutionCenterMessageAttachments","id":"file-1","attributes":{"uploadOperations":[{"method":"PUT","url":%q,"length":%d,"offset":0}]}}}`, storage.URL, len(content))
	ready := `{"data":{"type":"resolutionCenterDraftMessages","id":"draft-1","attributes":{"messageBody":"Example"},"relationships":{"resolutionCenterMessageAttachments":{"data":[{"type":"resolutionCenterMessageAttachments","id":"file-1"}]}}},"included":[{"type":"resolutionCenterMessageAttachments","id":"file-1","attributes":{"fileName":"attachment.txt","downloadUrl":"https://storage.example/file"}}]}`
	for _, test := range []struct {
		name, draft string
		send        bool
	}{
		{"complete", ready, true},
		{"concurrent file addition", strings.Replace(ready, `"id":"file-1"}]}`, `"id":"file-1"},{"type":"resolutionCenterMessageAttachments","id":"someone-elses-file"}]}`, 1), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			responses := []webReviewDraftHTTPResponse{
				{method: "POST", path: "/iris/v1/resolutionCenterDraftMessages", status: 201, body: webReviewDraftResponse("draft-1", "Example")},
				{method: "GET", path: draftPath, status: 200, body: webReviewDraftResponse("draft-1", "Example")},
				{method: "POST", path: attachmentPath, status: 201, body: reserve},
				{method: "PATCH", path: attachmentPath + "/file-1", status: 200, body: `{"data":{"type":"resolutionCenterMessageAttachments","id":"file-1"}}`},
				{method: "GET", path: draftPath, status: 200, body: test.draft},
			}
			if test.send {
				responses = append(responses, webReviewDraftHTTPResponse{method: "POST", path: "/iris/v1/resolutionCenterMessages", status: 201, body: `{"data":{"type":"resolutionCenterMessages","id":"sent-1"}}`}, webReviewDraftHTTPResponse{method: "GET", path: "/iris/v1/resolutionCenterThreads/thread-1/resolutionCenterMessages", status: 200, body: `{"data":[{"type":"resolutionCenterMessages","id":"sent-1","relationships":{"resolutionCenterMessageAttachments":{"data":[{"type":"resolutionCenterMessageAttachments","id":"file-1"}]}}}]}`})
			}
			requests := stubWebReviewDraftSequence(t, responses)
			d, out, _ := newWebTestDeps()
			cmd := newWebReviewReplyCommand(d)
			if err := cmd.FlagSet.Parse([]string{"--thread-id", "thread-1", "--message", "Example", "--attachment", "attachment.txt", "--confirm"}); err != nil {
				t.Fatal(err)
			}
			err := cmd.Exec(context.Background(), nil)
			if len(*requests) != len(responses) {
				t.Fatalf("requests = %v, want %d", *requests, len(responses))
			}
			if test.send {
				if err != nil || !strings.Contains(out.String(), "file-1") {
					t.Fatalf("reply error = %v, receipt = %s", err, out.String())
				}
			} else if err == nil || !strings.Contains(err.Error(), "not sent") {
				t.Fatalf("unexpected result with concurrent change: %v", err)
			}
		})
	}
}
