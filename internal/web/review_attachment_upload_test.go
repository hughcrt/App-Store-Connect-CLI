package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rudrankriyam/App-Store-Connect-CLI/internal/asc"
)

func TestUploadResolutionCenterDraftAttachment(t *testing.T) {
	for _, tc := range []struct {
		name        string
		file        string
		partCount   int
		uploadFails bool
		wrongCommit bool
	}{
		{name: "multipart", file: "four", partCount: 2},
		{name: "empty source with upload operation", partCount: 1},
		{name: "empty operation array still needs commit", file: "four"},
		{name: "transfer refusal leaves reservation", file: "four", partCount: 1, uploadFails: true},
		{name: "commit identity mismatch", wrongCommit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, err := os.CreateTemp(t.TempDir(), "review-evidence-*")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if _, err := file.WriteString(tc.file); err != nil {
				t.Fatal(err)
			}
			var uploaded atomic.Int32
			storage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				uploaded.Add(1)
				if r.Method != http.MethodPut || r.Header.Get("X-Part-Token") != "test-capability" ||
					r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Origin") != "" {
					t.Error("upload must use only the storage operation's headers")
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				expected := tc.file
				if tc.partCount == 2 {
					if r.URL.Path == "/first" {
						expected = tc.file[:2]
					} else {
						expected = tc.file[2:]
					}
				}
				if string(body) != expected || r.ContentLength != int64(len(expected)) {
					t.Errorf("uploaded %q, Content-Length %d; want %q", body, r.ContentLength, expected)
				}
				if tc.uploadFails {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, "secret-storage-response")
				}
			}))
			defer storage.Close()
			saved := http.DefaultTransport
			http.DefaultTransport = storage.Client().Transport
			t.Cleanup(func() { http.DefaultTransport = saved })
			ops := make([]asc.UploadOperation, 0, tc.partCount)
			for i := 0; i < tc.partCount; i++ {
				op := asc.UploadOperation{
					URL:            storage.URL + "/first?signature=secret-storage-query",
					RequestHeaders: []asc.HTTPHeader{{Name: "X-Part-Token", Value: "test-capability"}},
				}
				if tc.partCount > 1 {
					op.Offset, op.Length = int64(i*2), 2
					if i == 1 {
						op.URL = storage.URL + "/last?signature=secret-storage-query"
					}
				}
				ops = append(ops, op)
			}
			if tc.file == "" && len(ops) == 1 {
				if err := asc.ExecuteUploadOperationsFromFile(context.Background(), file, ops); err == nil || !strings.Contains(err.Error(), "non-positive length") {
					t.Fatalf("shared uploader default accepted an empty operation: %v", err)
				}
			}
			var reserveBody, commitBody []byte
			control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Accept") != "application/vnd.api+json" || r.Header.Get("Content-Type") != "application/vnd.api+json" || r.Header.Get("Cookie") == "" {
					t.Error("review request missing JSON:API headers or session")
				}
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/resolutionCenterMessageAttachments":
					reserveBody, _ = io.ReadAll(r.Body)
					encoded, err := json.Marshal(ops)
					if err != nil {
						t.Error(err)
					}
					_, _ = fmt.Fprintf(w, `{"data":{"type":"resolutionCenterMessageAttachments","id":"attachment-1","attributes":{"uploadOperations":%s}}}`, encoded)
				case r.Method == http.MethodPatch && r.URL.Path == "/resolutionCenterMessageAttachments/attachment-1":
					if int(uploaded.Load()) != tc.partCount {
						t.Error("commit attempted before all upload operations completed")
					}
					commitBody, _ = io.ReadAll(r.Body)
					id := "attachment-1"
					if tc.wrongCommit {
						id = "different"
					}
					_, _ = fmt.Fprintf(w, `{"data":{"type":"resolutionCenterMessageAttachments","id":%q,"attributes":{"assetDeliveryState":{"state":"COMPLETE"}}}}`, id)
				default:
					t.Errorf("unexpected review request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer control.Close()
			client := testWebClient(control)
			client.httpClient.Jar, _ = cookiejar.New(nil)
			controlURL, _ := url.Parse(control.URL)
			client.httpClient.Jar.SetCookies(controlURL, []*http.Cookie{{Name: "web-session", Value: "fake-cookie"}})
			id, err := client.UploadResolutionCenterDraftAttachment(context.Background(), "draft-1", " demo.pdf ", file, int64(len(tc.file)))
			if id != "attachment-1" || (err != nil) != (tc.uploadFails || tc.wrongCommit) {
				t.Fatalf("unexpected result: id=%q err=%v", id, err)
			}
			if got := int(uploaded.Load()); got != tc.partCount {
				t.Fatalf("uploaded %d parts, want %d", got, tc.partCount)
			}
			assertRawJSONEqual(t, reserveBody, fmt.Sprintf(`{"data":{"type":"resolutionCenterMessageAttachments","attributes":{"fileName":" demo.pdf ","fileSize":%d},"relationships":{"resolutionCenterDraftMessage":{"data":{"type":"resolutionCenterDraftMessages","id":"draft-1"}}}}}`, len(tc.file)))
			if tc.uploadFails {
				var storageError interface {
					HTTPStatusCode() int
					PresignedUploadError() bool
				}
				if len(commitBody) != 0 || !errors.As(err, &storageError) || !storageError.PresignedUploadError() ||
					storageError.HTTPStatusCode() != http.StatusBadRequest || strings.Contains(err.Error(), "secret-storage") || strings.Contains(err.Error(), "test-capability") {
					t.Fatalf("failed transfer sent a commit or disclosed its credentials: %v", err)
				}
			} else {
				assertRawJSONEqual(t, commitBody, `{"data":{"type":"resolutionCenterMessageAttachments","id":"attachment-1","attributes":{"uploaded":true}}}`)
			}
		})
	}
}

func TestUploadResolutionCenterDraftAttachmentRejectsChangedSizeBeforeReservation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected reservation for a changed attachment: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	file, err := os.CreateTemp(t.TempDir(), "evidence-*.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString("abcd"); err != nil {
		t.Fatal(err)
	}
	id, err := testWebClient(server).UploadResolutionCenterDraftAttachment(context.Background(), "draft-1", "evidence.txt", file, 3)
	if err == nil || id != "" {
		t.Fatalf("changed size returned id=%q, err=%v", id, err)
	}
}
