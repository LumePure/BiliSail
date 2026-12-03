package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func (s *Server) stream(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return sourceapi.Error(http.StatusInternalServerError, "stream_unavailable", "streaming is not supported by this server")
	}
	afterID, err := streamCursor(r)
	if err != nil {
		return err
	}
	const pageSize = 100
	initial, err := s.repository.ListStreamEvents(r.Context(), principal.ID, r.PathValue("source"),
		r.PathValue("account"), afterID, pageSize)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
		return nil
	}
	flusher.Flush()
	poll := time.NewTicker(s.options.StreamPollInterval)
	defer poll.Stop()
	heartbeat := time.NewTicker(s.options.StreamHeartbeat)
	defer heartbeat.Stop()
	events := initial
	for {
		for _, event := range events {
			encoded, err := json.Marshal(event)
			if err != nil {
				_ = writeSSEError(w, flusher, err)
				return nil
			}
			_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", event.ID, event.EventType, encoded); err != nil {
				return nil
			}
			afterID = event.ID
			flusher.Flush()
		}
		_ = controller.SetWriteDeadline(time.Time{})
		if len(events) < pageSize {
			select {
			case <-r.Context().Done():
				return nil
			case <-poll.C:
			case <-heartbeat.C:
				_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
					return nil
				}
				flusher.Flush()
			}
		}
		events, err = s.repository.ListStreamEvents(r.Context(), principal.ID, r.PathValue("source"),
			r.PathValue("account"), afterID, pageSize)
		if err != nil {
			if r.Context().Err() == nil {
				_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
				_ = writeSSEError(w, flusher, err)
			}
			return nil
		}
	}
}

func streamCursor(r *http.Request) (int64, error) {
	value := r.Header.Get("Last-Event-ID")
	if value == "" {
		value = r.URL.Query().Get("after")
	}
	return parseSequence(value)
}

func parseSequence(value string) (int64, error) {
	if value == "" {
		return 0, nil
	}
	cursor, err := strconv.ParseInt(value, 10, 64)
	if err != nil || cursor < 0 {
		return 0, sourceapi.Error(http.StatusBadRequest, "invalid_cursor", "cursor must be a non-negative integer")
	}
	return cursor, nil
}

func writeSSEError(w http.ResponseWriter, flusher http.Flusher, err error) error {
	apiErr, ok := sourceapi.AsAPIError(err)
	if !ok {
		apiErr = sourceapi.Error(http.StatusServiceUnavailable, "stream_unavailable", "stream event storage is unavailable")
	}
	encoded, encodeErr := json.Marshal(map[string]any{
		"apiVersion": sourceapi.ProtocolVersion,
		"error":      map[string]string{"code": apiErr.Code, "message": apiErr.Message},
	})
	if encodeErr != nil {
		return encodeErr
	}
	if _, writeErr := fmt.Fprintf(w, "event: error\ndata: %s\n\n", encoded); writeErr != nil {
		return writeErr
	}
	flusher.Flush()
	return nil
}
