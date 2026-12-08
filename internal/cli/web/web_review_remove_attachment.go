package web

import (
	"context"
	"flag"
	"fmt"
	"slices"
	"strings"

	"github.com/peterbourgon/ff/v3/ffcli"

	"github.com/rudrankriyam/App-Store-Connect-CLI/internal/asc"
	"github.com/rudrankriyam/App-Store-Connect-CLI/internal/cli/shared"
	webcore "github.com/rudrankriyam/App-Store-Connect-CLI/internal/web"
)

func newWebReviewRemoveAttachmentCommand(d *shared.Deps) *ffcli.Command {
	const command = "web review drafts remove-attachment"
	fs := d.NewFlagSet(command, flag.ExitOnError)
	app := fs.String("app", "", "App Store Connect app ID (or ASC_APP_ID env)")
	thread := fs.String("thread-id", "", "Resolution Center thread ID")
	draft := fs.String("draft-id", "", "ID of the unsent draft that holds the file")
	file := fs.String("attachment-id", "", "ID of the file to remove from the draft")
	confirm := fs.Bool("confirm", false, "Confirm removing the attachment")
	auth := bindWebSessionFlags(fs)
	output := d.BindOutputFlags(fs)

	return &ffcli.Command{
		Name:       "remove-attachment",
		ShortUsage: "asc web review drafts remove-attachment --app APP_ID --thread-id THREAD_ID --draft-id DRAFT_ID --attachment-id ATTACHMENT_ID --confirm",
		ShortHelp:  "Remove one file from an unsent Resolution Center draft.",
		FlagSet:    fs,
		UsageFunc:  d.DefaultUsageFunc,
		Exec: func(ctx context.Context, args []string) error {
			if err := validateWebReviewDraftOutput(d, output); err != nil {
				return err
			}
			appID, threadID, err := validateWebReviewDraftIDs(d, *app, *thread)
			if err != nil {
				return err
			}
			draftID, attachmentID := strings.TrimSpace(*draft), strings.TrimSpace(*file)
			if draftID == "" || attachmentID == "" {
				return d.UsageError("--draft-id and --attachment-id are required")
			}
			if err := d.RequireConfirm(*confirm); err != nil {
				return err
			}

			session, ctx, cancel, err := resolveWebSessionForCommandWith(ctx, d, auth)
			defer cancel()
			if err != nil {
				return withWebAuthHint(err, command)
			}
			client := newWebClientFn(session)
			if err := requireWebReviewThreadUnderApp(ctx, client, command, appID, threadID); err != nil {
				return err
			}
			before, err := client.GetResolutionCenterDraftMessage(ctx, threadID, false)
			if err != nil {
				return withWebAuthHint(err, command)
			}
			if before == nil || before.ID != draftID {
				return fmt.Errorf("%s: thread %q has no draft with ID %q", command, threadID, draftID)
			}
			hasTarget := func(a webcore.ReviewAttachment) bool { return a.AttachmentID == attachmentID }
			if !slices.ContainsFunc(before.Attachments, hasTarget) {
				return fmt.Errorf("%s: attachment %q does not belong to draft %q", command, attachmentID, draftID)
			}
			if err := client.DeleteResolutionCenterDraftAttachment(ctx, attachmentID); err != nil {
				return webReviewMutationError(err, command)
			}

			after, err := client.GetResolutionCenterDraftMessage(ctx, threadID, false)
			if err != nil {
				return fmt.Errorf("%s: removal accepted but post-read failed; inspect draft %q before retrying: %w", command, draftID, err)
			}
			if after == nil || after.ID != draftID || slices.ContainsFunc(after.Attachments, hasTarget) {
				return fmt.Errorf("%s: could not verify removal of %q from draft %q; inspect before retrying", command, attachmentID, draftID)
			}
			receipt := &asc.WebReviewDraftResult{AppID: appID, ThreadID: threadID, DraftID: draftID, AttachmentIDs: []string{attachmentID}, Action: "removed-attachment", Verified: true}
			if err := d.PrintOutput(receipt, *output.Output, *output.Pretty); err != nil {
				return fmt.Errorf("attachment %q was removed and verified but receipt output failed: %w", attachmentID, err)
			}
			return nil
		},
	}
}
