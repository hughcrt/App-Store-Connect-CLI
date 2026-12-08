package web

import (
	"context"
	"strings"
	"testing"
)

func TestWebReviewRemoveAttachmentMatchesDraft(t *testing.T) {
	const draftPath = "/iris/v1/resolutionCenterThreads/thread-1/resolutionCenterDraftMessage"
	const draft = `{"data":{"type":"resolutionCenterDraftMessages","id":"draft-1","attributes":{"messageBody":"Example"},"relationships":{"resolutionCenterMessageAttachments":{"data":[{"type":"resolutionCenterMessageAttachments","id":"attachment-1"}]}}}}`
	for _, test := range []struct{ name, id, after, wantError string }{
		{"removed", "attachment-1", webReviewDraftResponse("draft-1", "Example"), ""},
		{"wrong attachment", "another-id", "", "another-id"},
		{"provider still lists attachment", "attachment-1", draft, "verify"},
	} {
		t.Run(test.name, func(t *testing.T) {
			responses := []webReviewDraftHTTPResponse{
				{method: "GET", path: "/iris/v1/apps/app-1/resolutionCenterThreads", status: 200, body: webReviewDraftSingleThreadFixture},
				{method: "GET", path: draftPath, status: 200, body: draft},
			}
			if test.after != "" {
				responses = append(responses, webReviewDraftHTTPResponse{method: "DELETE", path: "/iris/v1/resolutionCenterMessageAttachments/attachment-1", status: 204}, webReviewDraftHTTPResponse{method: "GET", path: draftPath, status: 200, body: test.after})
			}
			requests := stubWebReviewDraftSequence(t, responses)
			cmd, _ := webReviewDraftCommand(t, "remove-attachment", "--app", "app-1", "--thread-id", "thread-1", "--draft-id", "draft-1", "--attachment-id", test.id, "--confirm")
			err := cmd.Exec(context.Background(), nil)
			if len(*requests) != len(responses) {
				t.Fatalf("requests = %v, want %d", *requests, len(responses))
			}
			if test.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("error = %v, want %q", err, test.wantError)
			}
		})
	}
}
