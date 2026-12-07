package mediafiles

import (
	"birthday-party/backend/internal/media"
	"bytes"
	"errors"
	"fmt"
	"image"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// Receive reads the one file of a request into a private file and checks it.
func (f *Files) Receive(reader *multipart.Reader, maxImageBytes, maxVideoBytes int64) (media.Received, error) {
	var upload media.Received
	part, filename, err := filePart(reader)
	if err != nil {
		return upload, err
	}
	upload.Filename = filename
	input, err := os.CreateTemp(filepath.Join(f.root, "tmp"), "receive-")
	if err != nil {
		return upload, err
	}
	upload.Path = input.Name()
	retained := false
	defer func() {
		input.Close()
		if !retained {
			os.Remove(upload.Path)
		}
	}()
	header := make([]byte, 512)
	n, readErr := io.ReadFull(part, header)
	header = header[:n]
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		return upload, &media.Error{Code: "photo_upload_failed"}
	}
	_, _, limit, tooLarge := kindOf(header, maxImageBytes, maxVideoBytes)
	upload.Size, err = io.Copy(input, io.LimitReader(io.MultiReader(bytes.NewReader(header), part), limit+1))
	if upload.Size > limit {
		return upload, &media.Error{Code: tooLarge}
	}
	if err != nil {
		return upload, &media.Error{Code: "photo_upload_failed"}
	}
	if _, err = reader.NextPart(); err != io.EOF {
		return upload, &media.Error{Code: "single_photo_required"}
	}
	if err = check(input, &upload, maxImageBytes, maxVideoBytes); err != nil {
		return upload, err
	}
	retained = true
	return upload, nil
}

// Chunk is one request of a file sent in several: Total bytes in all, of which
// this request carries those from Offset.
type Chunk struct {
	GuestID       int64
	UploadID      string // The validated X-Upload-ID.
	Offset, Total int64
}

// OffsetError answers a chunk that does not start where the partial file
// ends. Offset is that end: the browser resumes from there.
type OffsetError struct{ Offset int64 }

func (e *OffsetError) Error() string {
	return fmt.Sprintf("the partial upload holds %d bytes", e.Offset)
}

// A browser sends two files at a time; a few more partial files allow for
// transfers it abandoned without the disk filling with them.
const guestPartials = 6

// ReceiveChunk appends the request's file to the guest's partial file. It
// reports the bytes held so far, and the whole file, checked like Receive's,
// once the last one arrived. Bytes of a request that broke off stay: they are
// a valid beginning, and the next request learns from OffsetError where to
// resume. The partial file lives in tmp, so a restart discards it.
func (f *Files) ReceiveChunk(reader *multipart.Reader, chunk Chunk, maxImageBytes, maxVideoBytes int64) (upload media.Received, held int64, done bool, err error) {
	if chunk.Offset < 0 || chunk.Total < 1 || chunk.Offset >= chunk.Total {
		return upload, 0, false, &media.Error{Code: "invalid_body"}
	}
	path := f.partialPath(chunk.GuestID, chunk.UploadID)
	if !f.lockPartial(path) {
		return upload, 0, false, &media.Error{Code: "upload_in_progress"}
	}
	defer f.unlockPartial(path)
	if info, statErr := os.Stat(path); statErr == nil {
		held = info.Size()
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return upload, 0, false, statErr
	}
	if held != chunk.Offset {
		return upload, held, false, &OffsetError{Offset: held}
	}
	if held == 0 {
		others, globErr := filepath.Glob(f.partialPath(chunk.GuestID, "*"))
		if globErr != nil {
			return upload, 0, false, globErr
		}
		if len(others) >= guestPartials {
			return upload, 0, false, &media.Error{Code: "upload_queue_full"}
		}
	}
	part, filename, err := filePart(reader)
	if err != nil {
		return upload, held, false, err
	}
	upload.Filename, upload.Path = filename, path
	input, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return upload, held, false, err
	}
	discard := false
	defer func() {
		input.Close()
		if discard {
			os.Remove(path)
		}
	}()
	// The first bytes tell the kind, whose size limit the announced total must
	// respect: a file that is too large is refused at its first chunk.
	header := make([]byte, 512)
	if held == 0 {
		n, readErr := io.ReadFull(part, header)
		header = header[:n]
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			return upload, held, false, &media.Error{Code: "photo_upload_failed"}
		}
	} else {
		n, readErr := input.ReadAt(header, 0)
		header = header[:n]
		if readErr != nil && readErr != io.EOF {
			return upload, held, false, readErr
		}
	}
	if _, _, limit, tooLarge := kindOf(header, maxImageBytes, maxVideoBytes); chunk.Total > limit {
		discard = true
		return upload, held, false, &media.Error{Code: tooLarge}
	}
	body := io.Reader(part)
	if held == 0 {
		body = io.MultiReader(bytes.NewReader(header), part)
	}
	if _, err = input.Seek(held, io.SeekStart); err != nil {
		return upload, held, false, err
	}
	remaining := chunk.Total - held
	written, copyErr := io.Copy(input, io.LimitReader(body, remaining+1))
	if written > remaining {
		// More than announced: nothing of this file can be trusted.
		discard = true
		return upload, held, false, &media.Error{Code: "invalid_body"}
	}
	held += written
	if copyErr != nil {
		return upload, held, false, &media.Error{Code: "photo_upload_failed"}
	}
	if _, err = reader.NextPart(); err != io.EOF {
		discard = true
		return upload, held, false, &media.Error{Code: "single_photo_required"}
	}
	if held < chunk.Total {
		return upload, held, false, nil
	}
	upload.Size = held
	if err = check(input, &upload, maxImageBytes, maxVideoBytes); err != nil {
		discard = true
		return upload, held, false, err
	}
	return upload, held, true, nil
}

// RemoveStalePartials deletes the partial files no chunk reached since before.
func (f *Files) RemoveStalePartials(before time.Time) error {
	paths, err := filepath.Glob(filepath.Join(f.root, "tmp", "partial-*"))
	if err != nil {
		return err
	}
	var result error
	for _, path := range paths {
		if !f.lockPartial(path) {
			continue
		}
		if info, statErr := os.Stat(path); statErr == nil && info.ModTime().Before(before) {
			if removeErr := os.Remove(path); removeErr != nil {
				result = errors.Join(result, removeErr)
			}
		}
		f.unlockPartial(path)
	}
	return result
}

func (f *Files) partialPath(guestID int64, uploadID string) string {
	return filepath.Join(f.root, "tmp", fmt.Sprintf("partial-%d-%s", guestID, uploadID))
}

// lockPartial gives one request at a time a partial file. It reports false
// while another holds it.
func (f *Files) lockPartial(path string) bool {
	f.partialsMu.Lock()
	defer f.partialsMu.Unlock()
	if f.partials[path] {
		return false
	}
	if f.partials == nil {
		f.partials = map[string]bool{}
	}
	f.partials[path] = true
	return true
}

func (f *Files) unlockPartial(path string) {
	f.partialsMu.Lock()
	delete(f.partials, path)
	f.partialsMu.Unlock()
}

// filePart returns the request's file and its name, without control characters
// and bounded.
func filePart(reader *multipart.Reader) (*multipart.Part, string, error) {
	part, err := reader.NextPart()
	if err != nil || part.FormName() != "file" || part.FileName() == "" {
		return nil, "", &media.Error{Code: "photo_required"}
	}
	name := []rune(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, part.FileName()))
	name = name[:min(len(name), 240)]
	if len(name) == 0 {
		return part, "media", nil
	}
	return part, string(name), nil
}

// kindOf reads a file's kind from its first bytes, with the size limit of
// that kind and the error that exceeding it gets. Anything that is not a
// known video is checked as an image.
func kindOf(header []byte, maxImageBytes, maxVideoBytes int64) (kind media.Kind, format string, limit int64, tooLarge string) {
	if format = detectVideoFormat(header); format != "" {
		return media.KindVideo, format, maxVideoBytes, "video_too_large"
	}
	return media.KindImage, "", maxImageBytes, "photo_too_large"
}

// check completes upload from the Size bytes written to input: its kind and
// format, within the kind's limit, and for an image a supported format of
// bounded dimensions. It leaves the file on the disk, closed.
func check(input *os.File, upload *media.Received, maxImageBytes, maxVideoBytes int64) error {
	if upload.Size == 0 {
		return &media.Error{Code: "photo_required"}
	}
	header := make([]byte, 512)
	n, err := input.ReadAt(header, 0)
	if err != nil && err != io.EOF {
		return err
	}
	var limit int64
	var tooLarge string
	upload.Kind, upload.Format, limit, tooLarge = kindOf(header[:n], maxImageBytes, maxVideoBytes)
	if upload.Size > limit {
		return &media.Error{Code: tooLarge}
	}
	if upload.Kind == media.KindImage {
		if _, err = input.Seek(0, io.SeekStart); err != nil {
			return err
		}
		config, format, decodeErr := image.DecodeConfig(input)
		if decodeErr != nil || (format != "jpeg" && format != "png" && format != "webp") {
			return &media.Error{Code: "unsupported_photo_type"}
		}
		if config.Width <= 0 || config.Height <= 0 || int64(config.Width)*int64(config.Height) > media.MaxPhotoPixels {
			return &media.Error{Code: "photo_dimensions_too_large"}
		}
		upload.Format = format
	}
	if err = input.Sync(); err != nil {
		return err
	}
	return input.Close()
}
