package web

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rudrankriyam/App-Store-Connect-CLI/internal/cli/shared"
)

func TestWebReviewAttachmentPreservesSelectedPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows normally aliases trailing-space filenames")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "proof.png")
	if err := os.WriteFile(path, []byte("other file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+" ", []byte("intended file"), 0o600); err != nil {
		t.Fatal(err)
	}
	fs := flag.NewFlagSet("review", flag.ContinueOnError)
	paths := bindWebReviewAttachmentFlags(fs)
	if !shared.IsRepeatableFlag(fs.Lookup("attachment")) {
		t.Fatal("attachment must accept repeated paths through the root command parser")
	}
	if err := fs.Parse([]string{"--attachment", path + " "}); err != nil {
		t.Fatal(err)
	}
	d, _, _ := newWebTestDeps()
	files, err := openWebReviewAttachments(d, *paths)
	if err != nil {
		t.Fatal(err)
	}
	defer files.close()
	if len(files) != 1 {
		t.Fatalf("got %d attachments", len(files))
	}
	content, err := io.ReadAll(files[0].file)
	if err != nil || files[0].name != "proof.png " || string(content) != "intended file" {
		t.Fatalf("selected %q containing %q, err = %v", files[0].name, content, err)
	}
}

func TestWebReviewDraftAttachmentDryRunPreservesSavedBody(t *testing.T) {
	const draftPath = "/iris/v1/resolutionCenterThreads/thread-1/resolutionCenterDraftMessage"
	requests := stubWebReviewDraftSequence(t, []webReviewDraftHTTPResponse{
		{method: http.MethodGet, path: "/iris/v1/apps/app-1/resolutionCenterThreads", status: http.StatusOK, body: webReviewDraftSingleThreadFixture},
		{method: http.MethodGet, path: draftPath, status: http.StatusOK, body: webReviewDraftResponse("draft-1", "<p>Existing text</p>")},
	})
	d, stdout, stderr := newWebTestDeps()
	cmd := newWebReviewDraftUpdateCommand(d)
	files := t.TempDir()
	path := filepath.Join(files, "proof.png")
	if err := os.WriteFile(path, []byte("local attachment"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cmd.FlagSet.Lookup("attachment") == nil || cmd.FlagSet.Lookup("dry-run") == nil {
		t.Fatal("draft update needs --attachment and --dry-run")
	}
	if err := cmd.ParseAndRun(context.Background(), []string{"--app", "app-1", "--thread-id", "thread-1", "--attachment", path, "--dry-run", "--output", "json"}); err != nil {
		t.Fatalf("attachment-only dry run: %v", err)
	}
	var plan struct {
		DraftID         string `json:"draftId"`
		DryRun          bool   `json:"dryRun"`
		AttachmentCount int    `json:"attachmentCount"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &plan); err != nil || !plan.DryRun || plan.DraftID != "draft-1" || plan.AttachmentCount != 1 {
		t.Fatalf("unexpected plan %q: %v", stdout.String(), err)
	}
	if strings.Contains(stderr.String(), "deprecated") {
		t.Fatalf("absolute attachment path warned: %s", stderr.String())
	}
	if len(*requests) != 2 || strings.Contains(stdout.String(), "Existing text") {
		t.Fatalf("dry run wrote or exposed draft body: %#v %q", *requests, stdout.String())
	}
}

func TestWebReviewDraftValidatesEveryAttachmentBeforeMutation(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "proof.png")
	if err := os.WriteFile(first, []byte("synthetic image"), 0o600); err != nil {
		t.Fatal(err)
	}
	requests := stubWebReviewDraftSequence(t, nil)
	d, _, _ := newWebTestDeps()
	cmd := newWebReviewDraftCreateCommand(d)
	if cmd.FlagSet.Lookup("attachment") == nil {
		t.Fatal("draft create needs --attachment")
	}
	err := cmd.ParseAndRun(context.Background(), []string{"--app", "app-1", "--thread-id", "thread-1", "--message", "Proof", "--confirm", "--attachment", first, "--attachment", filepath.Join(dir, "missing.png")})
	if err == nil || !strings.Contains(err.Error(), "missing.png") || len(*requests) > 0 {
		t.Fatalf("missing second attachment: err = %v, requests = %#v", err, *requests)
	}
}

func TestWebReviewDraftStagesAndVerifiesAttachment(t *testing.T) {
	const (
		draftPath      = "/iris/v1/resolutionCenterThreads/thread-1/resolutionCenterDraftMessage"
		attachmentPath = "/iris/v1/resolutionCenterMessageAttachments"
		reservation    = `{"data":{"type":"resolutionCenterMessageAttachments","id":"file-2","attributes":{"uploadOperations":[]}}}`
		commit         = `{"data":{"type":"resolutionCenterMessageAttachments","id":"file-2"}}`
	)
	// Delivery state alone must never authorize a send.
	// Keep the signed value out of both diagnostics and receipts.
	draft := func(ids ...string) string {
		refs := make([]map[string]string, 0, len(ids))
		included := make([]map[string]any, 0, len(ids))
		for _, id := range ids {
			ready := !strings.HasSuffix(id, "-pending")
			id = strings.TrimSuffix(id, "-pending")
			ref := map[string]string{"type": "resolutionCenterMessageAttachments", "id": id}
			refs = append(refs, ref)
			attrs := map[string]string{"assetDeliveryState": "AVAILABLE"}
			if ready {
				attrs["downloadUrl"] = "https://example.test/temporary-signed-value"
			}
			included = append(included, map[string]any{"type": ref["type"], "id": id, "attributes": attrs})
		}
		raw, err := json.Marshal(map[string]any{
			"data": map[string]any{
				"type":          "resolutionCenterDraftMessages",
				"id":            "draft-1",
				"attributes":    map[string]string{"messageBody": "Stored body"},
				"relationships": map[string]any{"resolutionCenterMessageAttachments": map[string]any{"data": refs}},
			},
			"included": included,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for _, test := range []struct {
		name             string
		beforeUpload     string
		commitStatus     int
		verification     []string
		wantError        string
		wantRecordedID   bool
		cancelDuringWait bool
	}{
		{name: "existing and new files processed", beforeUpload: draft("file-1"), commitStatus: 200, verification: []string{draft("file-1"), draft("file-1-pending", "file-2"), draft("file-2", "file-1")}},
		{name: "other editor added file before upload", beforeUpload: draft("file-1", "other"), wantError: "before upload"},
		{name: "unrequested file appeared before verification", beforeUpload: draft("file-1"), commitStatus: 200, verification: []string{draft("file-1", "file-2", "other")}, wantError: "unexpected", wantRecordedID: true},
		{name: "processing lasts longer than a minute", beforeUpload: draft("file-1"), commitStatus: 200, verification: append(slices.Repeat([]string{draft("file-1", "file-2-pending")}, 31), draft("file-1", "file-2"))},
		{name: "pending download respects cancellation", beforeUpload: draft("file-1"), commitStatus: 200, verification: []string{draft("file-1", "file-2-pending")}, cancelDuringWait: true, wantError: context.Canceled.Error(), wantRecordedID: true},
		{name: "reservation retained on commit failure", beforeUpload: draft("file-1"), commitStatus: 409, wantError: "commit", wantRecordedID: true},
		{name: "draft changed while Apple processed files", beforeUpload: draft("file-1"), commitStatus: 200, verification: []string{webReviewDraftResponse("new-draft", "Stored body")}, wantError: "changed", wantRecordedID: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			responses := []webReviewDraftHTTPResponse{
				{method: "GET", path: "/iris/v1/apps/app-1/resolutionCenterThreads", status: 200, body: webReviewDraftSingleThreadFixture},
				{method: "GET", path: draftPath, status: 200, body: draft("file-1")},
				{method: "GET", path: draftPath, status: 200, body: test.beforeUpload},
			}
			if test.commitStatus > 0 {
				responses = append(responses, webReviewDraftHTTPResponse{method: "POST", path: attachmentPath, status: 201, body: reservation}, webReviewDraftHTTPResponse{method: "PATCH", path: attachmentPath + "/file-2", status: test.commitStatus, body: commit})
			}
			for _, body := range test.verification {
				responses = append(responses, webReviewDraftHTTPResponse{method: "GET", path: draftPath, status: 200, body: body})
			}
			requests := stubWebReviewDraftSequence(t, responses)
			d, out, stderr := newWebTestDeps()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			waits := 0
			d.After = func(interval time.Duration) <-chan time.Time {
				waits++
				if interval != 2*time.Second {
					t.Fatalf("poll interval = %s", interval)
				}
				if test.cancelDuringWait {
					cancel()
					return nil
				}
				c := make(chan time.Time)
				close(c)
				return c
			}
			path := filepath.Join(t.TempDir(), "proof.png")
			if err := os.WriteFile(path, []byte("proof"), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := newWebReviewDraftUpdateCommand(d)
			err := cmd.ParseAndRun(ctx, []string{"--app", "app-1", "--thread-id", "thread-1", "--draft-id", "draft-1", "--attachment", path, "--confirm", "--output", "json"})
			if len(*requests) != len(responses) {
				t.Fatalf("requests = %v, want %d", *requests, len(responses))
			}
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) || !strings.Contains(err.Error(), "draft-1") || test.wantRecordedID && !strings.Contains(err.Error(), "file-2") {
					t.Fatalf("got error %v, expected %q and recovery IDs", err, test.wantError)
				}
				if hint := shared.JSONRecoveryHint(err); !strings.Contains(hint, "asc web review threads --app APP_ID --drafts") || strings.Contains(hint, "file-2") {
					t.Fatalf("unexpected recovery hint %q", hint)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if want := len(test.verification) - 1; waits != want {
				t.Fatalf("waits = %d, want %d incomplete snapshots", waits, want)
			}
			if !strings.Contains(out.String(), `"attachmentIds":["file-2"]`) || !strings.Contains(out.String(), `"verified":true`) || strings.Contains(out.String()+stderr.String(), "temporary-signed-value") {
				t.Fatalf("receipt contained unexpected attachment metadata: %s", out.String())
			}
		})
	}
}
