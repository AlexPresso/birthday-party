package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// sendChunk sends data as the bytes from offset of a file of total bytes.
func sendChunk(t *testing.T, a *App, cookie *http.Cookie, id string, data []byte, offset, total int) *httptest.ResponseRecorder {
	t.Helper()
	r, _ := uploadRequest(t, cookie, id, data)
	r.Header.Set("X-Upload-Offset", strconv.Itoa(offset))
	r.Header.Set("X-Upload-Size", strconv.Itoa(total))
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	return w
}

func chunkOffset(t *testing.T, response *httptest.ResponseRecorder) int {
	t.Helper()
	var body struct {
		Offset *int `json:"offset"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Offset == nil {
		t.Fatalf("no offset in %s", response.Body.String())
	}
	return *body.Offset
}

func partialFiles(t *testing.T, a *App) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(a.config.DataDir, "tmp", "partial-*"))
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestFileSentInChunksIsPublishedWhole(t *testing.T) {
	t.Parallel()
	a := testApp(t)
	host, _ := admin(t, a)
	data := pngBytes(t)
	first, second := len(data)/3, 2*len(data)/3
	id, err := newUploadID()
	if err != nil {
		t.Fatal(err)
	}
	response := sendChunk(t, a, host, id, data[:first], 0, len(data))
	status(t, response, 200)
	if got := chunkOffset(t, response); got != first {
		t.Fatalf("offset after the first chunk = %d, want %d", got, first)
	}
	// Nothing is queued before the last chunk.
	if countRows(t, a, "SELECT COUNT(*) FROM upload_jobs") != 0 {
		t.Fatal("a job exists before the file is complete")
	}
	response = sendChunk(t, a, host, id, data[first:second], first, len(data))
	status(t, response, 200)
	response = sendChunk(t, a, host, id, data[second:], second, len(data))
	status(t, response, 202)
	accepted := parseJob(t, response)
	if accepted.ClientUploadID != id || accepted.Filename != "holiday.png" || accepted.Status != "queued" {
		t.Fatalf("accepted job = %+v", accepted)
	}
	claimed, err := a.claimUpload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	a.processUpload(t.Context(), claimed)
	job := waitForUpload(t, a, host, accepted.ID, "ready")
	if job.Photo == nil {
		t.Fatalf("job = %+v", job)
	}
	original := request(t, a, "GET", job.Photo.URL, nil, host)
	status(t, original, 200)
	if !bytes.Equal(original.Body.Bytes(), data) {
		t.Fatal("the published file differs from the bytes sent")
	}
	if left := partialFiles(t, a); len(left) != 0 {
		t.Fatalf("partial files left: %v", left)
	}
	// The answer to the last chunk was lost: sending it again finds the job.
	again := sendChunk(t, a, host, id, data[second:], second, len(data))
	status(t, again, 202)
	if parseJob(t, again).ID != job.ID {
		t.Fatal("a repeated last chunk made another job")
	}
}

func TestChunkedUploadResumesWhereTheServerStands(t *testing.T) {
	t.Parallel()
	a := testApp(t)
	host, _ := admin(t, a)
	visitor, _, _ := guest(t, a, host, "Visitor")
	data := pngBytes(t)
	half := len(data) / 2
	id, err := newUploadID()
	if err != nil {
		t.Fatal(err)
	}
	status(t, sendChunk(t, a, host, id, data[:half], 0, len(data)), 200)
	// The browser never saw that answer and sends the first chunk again.
	repeated := sendChunk(t, a, host, id, data[:half], 0, len(data))
	assertWelcomeError(t, repeated, 409, "upload_offset_mismatch")
	if got := chunkOffset(t, repeated); got != half {
		t.Fatalf("the server stands at %d, want %d", got, half)
	}
	// Another guest cannot continue it: their own file by that name is empty.
	foreign := sendChunk(t, a, visitor, id, data[half:], half, len(data))
	assertWelcomeError(t, foreign, 409, "upload_offset_mismatch")
	if got := chunkOffset(t, foreign); got != 0 {
		t.Fatalf("another guest was told %d bytes", got)
	}
	status(t, sendChunk(t, a, host, id, data[half:], half, len(data)), 202)
}

func TestChunkedUploadRefusals(t *testing.T) {
	t.Parallel()
	a := testApp(t)
	host, _ := admin(t, a)
	data := pngBytes(t)
	newID := func() string {
		id, err := newUploadID()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	half := len(data) / 2

	// An offset travels with a size and an upload ID.
	r, _ := uploadRequest(t, host, newID(), data)
	r.Header.Set("X-Upload-Offset", "0")
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	assertWelcomeError(t, w, 400, "invalid_body")
	r, _ = uploadRequest(t, host, "", data)
	r.Header.Del("X-Upload-ID")
	r.Header.Set("X-Upload-Offset", "0")
	r.Header.Set("X-Upload-Size", strconv.Itoa(len(data)))
	w = httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	assertWelcomeError(t, w, 400, "invalid_upload_id")
	assertWelcomeError(t, sendChunk(t, a, host, newID(), data, len(data), len(data)), 400, "invalid_body")

	// A file announced above its kind's limit stops at the first chunk.
	setTestUploadLimits(t, a, 1, 1)
	assertWelcomeError(t, sendChunk(t, a, host, newID(), data[:half], 0, 2<<20), 413, "photo_too_large")
	// More bytes than announced, and a file that is no image once whole.
	assertWelcomeError(t, sendChunk(t, a, host, newID(), data, 0, len(data)-1), 400, "invalid_body")
	id := newID()
	status(t, sendChunk(t, a, host, id, []byte("not an "), 0, 12), 200)
	assertWelcomeError(t, sendChunk(t, a, host, id, []byte("image"), 7, 12), 415, "unsupported_photo_type")
	if left := partialFiles(t, a); len(left) != 0 {
		t.Fatalf("refused uploads left partial files: %v", left)
	}

	// A guest holds a bounded number of unfinished files.
	for range 6 {
		status(t, sendChunk(t, a, host, newID(), data[:half], 0, len(data)), 200)
	}
	assertWelcomeError(t, sendChunk(t, a, host, newID(), data[:half], 0, len(data)), 409, "upload_queue_full")
}

func TestAbandonedChunksAreRemoved(t *testing.T) {
	t.Parallel()
	a := testApp(t)
	host, _ := admin(t, a)
	data := pngBytes(t)
	id, err := newUploadID()
	if err != nil {
		t.Fatal(err)
	}
	status(t, sendChunk(t, a, host, id, data[:10], 0, len(data)), 200)
	if err = a.mediaFiles.RemoveStalePartials(time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if len(partialFiles(t, a)) != 1 {
		t.Fatal("a recent partial file was removed")
	}
	old := time.Now().Add(-48 * time.Hour)
	if err = os.Chtimes(partialFiles(t, a)[0], old, old); err != nil {
		t.Fatal(err)
	}
	if err = a.mediaFiles.RemoveStalePartials(time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if left := partialFiles(t, a); len(left) != 0 {
		t.Fatalf("an abandoned partial file stayed: %v", left)
	}
	// The browser comes back later: it starts again from nothing.
	late := sendChunk(t, a, host, id, data[10:], 10, len(data))
	assertWelcomeError(t, late, 409, "upload_offset_mismatch")
	if got := chunkOffset(t, late); got != 0 {
		t.Fatalf("offset after removal = %d", got)
	}
}

func TestChunkSizeIsAHostSetting(t *testing.T) {
	t.Parallel()
	a := testApp(t)
	host, _ := admin(t, a)
	photos := request(t, a, "GET", "/api/photos", nil, host)
	status(t, photos, 200)
	if !strings.Contains(photos.Body.String(), fmt.Sprintf(`"chunkBytes":%d`, 50<<20)) {
		t.Fatalf("default chunk size missing from %s", photos.Body.String())
	}
	current := request(t, a, "GET", "/api/admin/config", nil, host)
	status(t, current, 200)
	if !strings.Contains(current.Body.String(), `"chunkSizeMB":50`) {
		t.Fatalf("configuration = %s", current.Body.String())
	}
	put := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		var value any
		if err := json.Unmarshal([]byte(body), &value); err != nil {
			t.Fatal(err)
		}
		return request(t, a, "PUT", "/api/admin/config", value, host)
	}
	valid := current.Body.String()
	for _, invalid := range []string{
		strings.Replace(valid, `"chunkSizeMB":50`, `"chunkSizeMB":0`, 1),
		strings.Replace(valid, `"chunkSizeMB":50`, `"chunkSizeMB":1025`, 1),
		strings.Replace(valid, `"chunkSizeMB":50,`, ``, 1),
	} {
		if response := put(invalid); response.Code != 400 {
			t.Fatalf("an invalid chunk size answered %d: %s", response.Code, response.Body.String())
		}
	}
	status(t, put(strings.Replace(valid, `"chunkSizeMB":50`, `"chunkSizeMB":90`, 1)), 200)
	photos = request(t, a, "GET", "/api/photos", nil, host)
	if !strings.Contains(photos.Body.String(), fmt.Sprintf(`"chunkBytes":%d`, 90<<20)) {
		t.Fatalf("saved chunk size missing from %s", photos.Body.String())
	}
}
