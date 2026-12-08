package asc

import (
	"fmt"
	"strings"
)

// WebReviewDraftResult is the redacted receipt for an unsent
// Resolution Center draft mutation.
type WebReviewDraftResult struct {
	AppID           string   `json:"appId"`
	ThreadID        string   `json:"threadId"`
	DraftID         string   `json:"draftId"`
	Action          string   `json:"action"`
	Verified        bool     `json:"verified"`
	AttachmentIDs   []string `json:"attachmentIds,omitempty"`
	AttachmentCount int      `json:"attachmentCount,omitempty"`
	DryRun          bool     `json:"dryRun,omitempty"`
}

func webReviewDraftResultRows(result *WebReviewDraftResult) ([]string, [][]string) {
	rows := [][]string{
		{"Draft", "App ID", result.AppID},
		{"Draft", "Thread ID", result.ThreadID},
		{"Draft", "Draft ID", result.DraftID},
		{"Draft", "Action", result.Action},
		{"Draft", "Verified", fmt.Sprintf("%t", result.Verified)},
	}
	if result.DryRun {
		rows = append(rows, []string{"Draft", "Dry Run", "true"})
	}
	if result.AttachmentCount > 0 {
		rows = append(rows, []string{"Draft", "Attachment Count", fmt.Sprint(result.AttachmentCount)})
	}
	if len(result.AttachmentIDs) > 0 {
		rows = append(rows, []string{"Draft", "Attachment IDs", strings.Join(result.AttachmentIDs, ", ")})
	}
	return []string{"Section", "Field", "Value"}, rows
}
