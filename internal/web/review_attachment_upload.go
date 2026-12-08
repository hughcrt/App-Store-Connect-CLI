package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/rudrankriyam/App-Store-Connect-CLI/internal/asc"
)

const reviewMessageAttachmentType = "resolutionCenterMessageAttachments"

// Keep machine-readable status without carrying a storage URL or response text.
type reviewAttachmentUploadHTTPError int

func (e reviewAttachmentUploadHTTPError) Error() string {
	return fmt.Sprintf("upload of review attachment bytes failed (HTTP %d)", int(e))
}

func (e reviewAttachmentUploadHTTPError) HTTPStatusCode() int        { return int(e) }
func (e reviewAttachmentUploadHTTPError) PresignedUploadError() bool { return true }

func reviewAttachmentRequestHeaders() http.Header {
	headers := irisRequestHeaders()
	headers.Set("Accept", "application/vnd.api+json")
	headers.Set("Content-Type", "application/vnd.api+json")
	return headers
}

// UploadResolutionCenterDraftAttachment reserves, uploads and commits one file
// on an unsent draft. Once known, the reservation ID is returned on errors as
// well, so callers can inspect the draft without repeating a write.
func (c *Client) UploadResolutionCenterDraftAttachment(ctx context.Context, draftID, fileName string, file *os.File, fileSize int64) (string, error) {
	draftID = strings.TrimSpace(draftID)
	if draftID == "" || fileName == "" || file == nil {
		return "", errors.New("review attachment requires a draft ID, file name and open file")
	}
	info, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("stat review attachment: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() != fileSize {
		return "", errors.New("review attachment must be a regular file of the selected size")
	}
	path := "/" + reviewMessageAttachmentType
	headers := reviewAttachmentRequestHeaders()
	reserve := map[string]any{"data": map[string]any{
		"type":       reviewMessageAttachmentType,
		"attributes": map[string]any{"fileName": fileName, "fileSize": fileSize},
		"relationships": map[string]any{"resolutionCenterDraftMessage": map[string]any{
			"data": resourceRef{Type: "resolutionCenterDraftMessages", ID: draftID},
		}},
	}}
	raw, err := c.doRequestBase(ctx, c.baseURL, http.MethodPost, path, reserve, headers)
	if err != nil {
		return "", fmt.Errorf("reserve review attachment: %w", err)
	}
	var reserved asc.SingleResponse[struct {
		UploadOperations json.RawMessage `json:"uploadOperations"`
	}]
	if err := json.Unmarshal(raw, &reserved); err != nil || reserved.Data.Type != reviewMessageAttachmentType {
		return "", errors.New("review attachment reservation did not return an identifiable attachment")
	}
	id := reserved.Data.ID
	if strings.TrimSpace(id) == "" || id == "." || id == ".." || strings.ContainsAny(id, "?#") || strings.Contains(id, "://") {
		return "", errors.New("review attachment reservation did not return a valid resource ID")
	}
	var operations []asc.UploadOperation
	if err := json.Unmarshal(reserved.Data.Attributes.UploadOperations, &operations); err != nil || operations == nil {
		return id, errors.New("review attachment reservation did not return valid upload operations")
	}
	// Apple's uploader permits an explicitly empty array. In that case the
	// service has not requested any bytes; it still expects the commit.
	if len(operations) > 0 {
		if err := uploadReviewAttachmentParts(ctx, file, fileSize, operations); err != nil {
			return id, err
		}
	}
	commit := map[string]any{"data": map[string]any{
		"type": reviewMessageAttachmentType, "id": id, "attributes": map[string]bool{"uploaded": true},
	}}
	raw, err = c.doRequestBase(ctx, c.baseURL, http.MethodPatch, path+"/"+url.PathEscape(id), commit, headers)
	if err != nil {
		return id, fmt.Errorf("commit review attachment: %w", err)
	}
	committed, _, err := decodeResolutionCenterWriteResource(raw, "review attachment commit", reviewMessageAttachmentType)
	if err != nil {
		return id, err
	}
	if committed.ID != id {
		return id, errors.New("review attachment commit returned a different attachment ID")
	}
	return id, nil
}

// Apple supplies the storage target, headers and byte range for each part. Use
// the dedicated asset transport here: the web client's cookie jar and broker
// bearer token are only for App Store Connect.
func uploadReviewAttachmentParts(ctx context.Context, file *os.File, size int64, operations []asc.UploadOperation) error {
	sort.Slice(operations, func(i, j int) bool { return operations[i].Offset < operations[j].Offset })
	var next int64
	for i := range operations {
		op := &operations[i]
		if op.Method == "" {
			op.Method = http.MethodPut
		}
		// The web uploader sends the entire buffer for a single operation.
		if len(operations) == 1 && op.Offset == 0 && op.Length == 0 {
			op.Length = size
		}
		target, err := url.Parse(op.URL)
		if err != nil || target.Scheme != "https" || target.Hostname() == "" || target.User != nil || target.Fragment != "" {
			return fmt.Errorf("review attachment part %d has an invalid HTTPS upload URL", i+1)
		}
		switch strings.ToUpper(strings.TrimSpace(op.Method)) {
		case http.MethodPut, http.MethodPost:
		default:
			return fmt.Errorf("review attachment part %d has an unsupported upload method", i+1)
		}
		if op.Offset != next || op.Length < 0 || (op.Length == 0 && size != 0) || op.Length > size-next {
			return fmt.Errorf("review attachment part %d has an invalid byte range", i+1)
		}
		next += op.Length
	}
	if next != size {
		return errors.New("review attachment upload operations do not cover the whole file")
	}
	if err := asc.ExecuteUploadOperationsFromFile(ctx, file, operations, asc.WithEmptyUploadSource()); err != nil {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		// A storage provider may carry the capability in the URL path or
		// echo a signed header in an error. Publish only the HTTP status.
		var status interface{ HTTPStatusCode() int }
		if errors.As(err, &status) {
			return reviewAttachmentUploadHTTPError(status.HTTPStatusCode())
		}
		return errors.New("upload of review attachment bytes failed")
	}
	return nil
}
