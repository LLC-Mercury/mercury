package httpapi

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"mercury/internal/launch"
	"mercury/internal/studio"
)

// Speech on public pages: the page reads answers aloud with the app's speech
// model and turns a recording into text. Both go through the page's own
// visitor, access and rate-limit rules.

// maxRecording is the largest recording the page may send.
const maxRecording = 10 << 20

// maxRecordingSeconds is the longest recording the page offers; spend is
// estimated from the size when the provider does not report the length.
const maxRecordingSeconds = 60

func audioModel(a *launch.AudioModel) studio.AudioModel {
	return studio.AudioModel{CredentialID: a.CredentialID, Model: a.Model, Voice: a.Voice, Format: a.Format}
}

func (s *Server) pageSpeak(w http.ResponseWriter, r *http.Request, v visitor) {
	m := v.page.Site.Voice.TTS
	if m == nil {
		writeError(w, http.StatusNotFound, "not_found", "this page has no speech model: use the browser's voice")
		return
	}
	var in struct {
		Text string `json:"text"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	sp, err := s.d.Studio.Speak(r.Context(), v.page.OrbitID, v.page.ID, audioModel(m), strings.TrimSpace(in.Text))
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", sp.ContentType)
	h.Set("Cache-Control", "no-store")
	_, _ = w.Write(sp.Audio)
}

// recordingName names an upload for the provider, which guesses the format
// from the extension.
func recordingName(contentType string) (name, ctype string, ok bool) {
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return "", "", false
	}
	switch mt {
	case "audio/webm", "video/webm":
		return "audio.webm", "audio/webm", true
	case "audio/ogg", "application/ogg":
		return "audio.ogg", "audio/ogg", true
	case "audio/mp4", "audio/x-m4a", "audio/m4a":
		return "audio.m4a", "audio/mp4", true
	case "audio/mpeg", "audio/mp3":
		return "audio.mp3", "audio/mpeg", true
	case "audio/wav", "audio/x-wav", "audio/wave":
		return "audio.wav", "audio/wav", true
	}
	return "", "", false
}

// isRecording is the one request apart from JSON and file uploads that the
// API accepts: a recording posted to a public page.
func isRecording(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/public/") && strings.HasSuffix(r.URL.Path, "/stt")
}

func (s *Server) pageTranscribe(w http.ResponseWriter, r *http.Request, v visitor) {
	m := v.page.Site.Voice.STT
	if m == nil {
		writeError(w, http.StatusNotFound, "not_found", "this page has no speech-to-text model")
		return
	}
	name, ctype, ok := recordingName(r.Header.Get("Content-Type"))
	if !ok {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "send the recording as audio/webm, audio/ogg, audio/mp4, audio/mpeg or audio/wav")
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxRecording+1))
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig) || len(data) > maxRecording:
		writeError(w, http.StatusRequestEntityTooLarge, "recording_too_large", "a recording may be 10 MB at most (about a minute)")
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_request", "unreadable recording")
		return
	case len(data) == 0:
		writeError(w, http.StatusBadRequest, "bad_request", "the recording is empty")
		return
	}
	// A rough length for the books when the provider does not report one:
	// compressed speech is about 4 KB a second.
	est := min(float64(maxRecordingSeconds), max(1, float64(len(data))/4000))
	lang := r.URL.Query().Get("lang")
	if len(lang) > 8 || strings.ContainsAny(lang, " /\\\"") {
		lang = ""
	}
	out, err := s.d.Studio.Transcribe(r.Context(), v.page.OrbitID, v.page.ID, audioModel(m), name, ctype, data, lang, est)
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"text": out})
}
