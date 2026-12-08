package web

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rudrankriyam/App-Store-Connect-CLI/internal/cli/shared"
	webcore "github.com/rudrankriyam/App-Store-Connect-CLI/internal/web"
)

// Use the same regular-file opening policy as the reply body. Keep descriptors
// open until the upload ends so renaming or replacing a path cannot swap data.
type webReviewAttachmentFile struct {
	file *os.File
	name string
	size int64
}

type webReviewAttachments []webReviewAttachmentFile

func bindWebReviewAttachmentFlags(fs *flag.FlagSet) *[]string {
	var paths shared.RepeatablePathFlag
	fs.Var(&paths, "attachment", "Attach a local file to this Resolution Center draft (repeatable)")
	return (*[]string)(&paths)
}

func openWebReviewAttachments(d *shared.Deps, paths []string) (webReviewAttachments, error) {
	var files webReviewAttachments
	for _, path := range paths {
		file, err := d.OpenRegularFile("--attachment", path)
		if err != nil {
			files.close()
			return nil, err
		}
		info, err := file.Stat()
		if err != nil {
			_ = file.Close()
			files.close()
			return nil, fmt.Errorf("stat --attachment: %w", err)
		}
		files = append(files, webReviewAttachmentFile{file: file, name: filepath.Base(path), size: info.Size()})
	}
	return files, nil
}

func (files webReviewAttachments) close() {
	for _, f := range files {
		_ = f.file.Close()
	}
}

func (files webReviewAttachments) requestContext(ctx context.Context, d *shared.Deps) (context.Context, context.CancelFunc) {
	var bytes int64
	for _, f := range files {
		bytes += f.size
	}
	return d.ResolvedUploadTimeout(ctx, shared.MediaUploadTimeoutForWork(len(files), bytes))
}

// The App Store Connect reply editor enables Send when every attachment has a
// downloadUrl. The web client exposes just its presence on draft reads.
func webReviewAttachmentReady(item webcore.ReviewAttachment) bool {
	return item.Downloadable
}

// Keep the IDs observed on the selected draft before changing its body or files.
func webReviewExistingAttachmentIDs(draft *webcore.ResolutionCenterDraftMessage) ([]string, error) {
	seen := make(map[string]bool, len(draft.Attachments))
	ids := make([]string, 0, len(draft.Attachments))
	for _, a := range draft.Attachments {
		if a.AttachmentID == "" || seen[a.AttachmentID] {
			return nil, fmt.Errorf("draft %q returned missing or duplicate attachment IDs", draft.ID)
		}
		ids = append(ids, a.AttachmentID)
		seen[a.AttachmentID] = true
	}
	return ids, nil
}

// stageWebReviewAttachments returns every reservation ID Apple acknowledged,
// including on partial failure. Reads may be repeated; uploads are not restarted.
func stageWebReviewAttachments(ctx context.Context, d *shared.Deps, client *webcore.Client, threadID, draftID, body string, files webReviewAttachments, existingIDs ...string) ([]string, error) {
	var ids []string
	if len(files) == 0 {
		return ids, nil
	}
	draft, err := readMatchingAttachmentDraft(ctx, client, threadID, draftID, body)
	if err != nil {
		return ids, webReviewStagingError(draftID, ids, err)
	}
	expected := make(map[string]string, len(existingIDs)+len(files))
	for _, id := range existingIDs {
		expected[id] = ""
	}
	if len(draft.Attachments) != len(expected) {
		return ids, webReviewStagingError(draftID, ids, fmt.Errorf("the draft's attachment set changed before upload"))
	}
	if _, err := webReviewExpectedAttachmentsReady(draft, expected); err != nil {
		return ids, webReviewStagingError(draftID, ids, err)
	}
	for _, f := range files {
		id, err := client.UploadResolutionCenterDraftAttachment(ctx, draftID, f.name, f.file, f.size)
		if id != "" {
			if _, exists := expected[id]; exists {
				return ids, webReviewStagingError(draftID, ids, fmt.Errorf("Apple returned a previously recorded attachment ID %q", id))
			}
			ids = append(ids, id)
			expected[id] = f.name
		}
		if err != nil {
			return ids, webReviewStagingError(draftID, ids, err)
		}
		if id == "" {
			return ids, webReviewStagingError(draftID, ids, fmt.Errorf("upload of %q returned no attachment ID", f.name))
		}
	}

	// Large attachments can take several minutes to process. The upload
	// context bounds the entire operation, including these verification reads.
	for {
		current, err := readMatchingAttachmentDraft(ctx, client, threadID, draftID, body)
		if err != nil {
			return ids, webReviewStagingError(draftID, ids, err)
		}
		ready, err := webReviewExpectedAttachmentsReady(current, expected)
		if err != nil {
			return ids, webReviewStagingError(draftID, ids, err)
		}
		if ready {
			return ids, nil
		}
		select {
		case <-ctx.Done():
			return ids, webReviewStagingError(draftID, ids, fmt.Errorf("waiting for downloadable draft attachments: %w", ctx.Err()))
		case <-d.After(2 * time.Second):
		}
	}
}

func webReviewExpectedAttachmentsReady(draft *webcore.ResolutionCenterDraftMessage, expected map[string]string) (bool, error) {
	seen := make(map[string]bool, len(draft.Attachments))
	allReady := len(draft.Attachments) == len(expected)
	for _, item := range draft.Attachments {
		id := item.AttachmentID
		name, ok := expected[id]
		if !ok || seen[id] {
			return false, fmt.Errorf("draft returned an unexpected or duplicate attachment ID %q", id)
		}
		seen[id] = true
		if name != "" && item.FileName != "" && item.FileName != name {
			return false, fmt.Errorf("attachment %q has an unexpected file name", id)
		}
		if !webReviewAttachmentReady(item) {
			allReady = false
		}
	}
	return allReady, nil
}

func readMatchingAttachmentDraft(ctx context.Context, client *webcore.Client, threadID, draftID, body string) (*webcore.ResolutionCenterDraftMessage, error) {
	draft, err := client.GetResolutionCenterDraftMessage(ctx, threadID, false)
	if err != nil {
		return nil, err
	}
	if draft == nil || draft.ID != draftID || draft.MessageBody != body {
		return nil, fmt.Errorf("draft %q or its body changed on thread %q", draftID, threadID)
	}
	return draft, nil
}

func webReviewStagingError(draftID string, ids []string, err error) error {
	known := ""
	if len(ids) > 0 {
		known = "; recorded attachment IDs: " + strings.Join(ids, ", ")
	}
	const hint = "The reply was not sent. " + inspectReviewDraft + " Check which files were attached before retrying."
	failure := fmt.Errorf("draft %q was not sent%s: %w", draftID, known, err)
	return shared.WithJSONRecoveryHint(&shared.HintedError{Err: failure, Hint: hint}, hint)
}
