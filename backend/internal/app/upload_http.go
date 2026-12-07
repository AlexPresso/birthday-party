package app

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	"birthday-party/backend/internal/access"
	"birthday-party/backend/internal/adapters/mediafiles"
	"birthday-party/backend/internal/media"
)

var uploadUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89aAbB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)

func (a *App) getUpload(w http.ResponseWriter, r *http.Request, viewer access.Viewer) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	job, err := a.media.Upload(r.Context(), id, viewer.Guest.ID)
	if err != nil {
		failError(w, err)
		return
	}
	respond(w, http.StatusOK, job)
}

func (a *App) listUploads(w http.ResponseWriter, r *http.Request, viewer access.Viewer) {
	items, err := a.media.Recent(r.Context(), viewer.Guest.ID)
	if err != nil {
		failError(w, err)
		return
	}
	respond(w, http.StatusOK, map[string]any{"items": items})
}

// uploadPhoto receives one file, whole or as one of its chunks. A browser
// splits a file larger than the configured chunk size: each request then says
// where its bytes start and how many the file has, the answer to all but the
// last is the offset reached, and the last is accepted like a whole file.
func (a *App) uploadPhoto(w http.ResponseWriter, r *http.Request, viewer access.Viewer) {
	clientID := strings.ToLower(r.Header.Get("X-Upload-ID"))
	if clientID != "" && !uploadUUID.MatchString(clientID) {
		fail(w, "invalid_upload_id")
		return
	}
	chunk, err := requestedChunk(r, viewer.Guest.ID, clientID)
	if err != nil {
		failError(w, err)
		return
	}
	destination, err := parseUploadDestination(r, viewer)
	if err != nil {
		failError(w, err)
		return
	}
	existing, err := a.media.Inspect(r.Context(), viewer.Guest.ID, clientID, &destination)
	if err != nil {
		failError(w, err)
		return
	}
	if existing != nil {
		respond(w, http.StatusAccepted, existing)
		return
	}
	if clientID == "" {
		clientID, err = media.NewUploadID()
		if err != nil {
			failError(w, err)
			return
		}
	}
	limits, ok := a.currentUploadLimits(w, r)
	if !ok {
		return
	}
	bodyLimit := max(limits.ImageBytes, limits.VideoBytes) + multipartOverhead
	release, ok := a.acquireReceiver(w, r, viewer.Guest.ID, bodyLimit)
	if !ok {
		return
	}
	defer release()
	// Decide before reading the body, counting every reception in progress
	// and the chunks that will follow this one.
	later := int64(0)
	if chunk != nil {
		later = max(0, chunk.Total-chunk.Offset-receptionSize(r, bodyLimit))
	}
	if err = a.checkStorage(r.Context(), limits, later); err != nil {
		failError(w, err)
		return
	}
	boundReception(w, r, bodyLimit)
	reader, err := r.MultipartReader()
	if err != nil {
		fail(w, "photo_required")
		return
	}
	var input media.Received
	if chunk == nil {
		input, err = a.mediaFiles.Receive(reader, limits.ImageBytes, limits.VideoBytes)
	} else {
		var held int64
		var done bool
		input, held, done, err = a.mediaFiles.ReceiveChunk(reader, *chunk, limits.ImageBytes, limits.VideoBytes)
		var elsewhere *mediafiles.OffsetError
		if errors.As(err, &elsewhere) {
			const code = "upload_offset_mismatch"
			respond(w, apiErrors[code].status, map[string]any{"code": code, "error": apiErrors[code].message, "offset": elsewhere.Offset})
			return
		}
		if err == nil && !done {
			respond(w, http.StatusOK, map[string]int64{"offset": held})
			return
		}
	}
	if err != nil {
		failError(w, err)
		return
	}
	defer a.mediaFiles.RemoveReceived(input)
	job, err := a.media.Accept(r.Context(), viewer.Guest.ID, clientID, input, destination)
	if err != nil {
		failError(w, err)
		return
	}
	a.mediaWake.notify()
	a.watchStorage(r.Context())
	respond(w, http.StatusAccepted, job)
}

// requestedChunk reads where a chunk starts and how large its file is, sent
// together and with an upload ID that names the file across its requests. It
// returns nil for a file sent whole.
func requestedChunk(r *http.Request, guestID int64, clientID string) (*mediafiles.Chunk, error) {
	offset, err := optionalHeaderNumber(r, "X-Upload-Offset", maxConfiguredUploadBytes)
	if err != nil {
		return nil, err
	}
	total, err := optionalHeaderNumber(r, "X-Upload-Size", maxConfiguredUploadBytes)
	if err != nil {
		return nil, err
	}
	if offset == nil && total == nil {
		return nil, nil
	}
	if offset == nil || total == nil {
		return nil, &media.Error{Code: "invalid_body"}
	}
	if clientID == "" {
		return nil, &media.Error{Code: "invalid_upload_id"}
	}
	return &mediafiles.Chunk{GuestID: guestID, UploadID: clientID, Offset: *offset, Total: *total}, nil
}
