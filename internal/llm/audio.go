package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
)

// ErrNoAudio means the provider has no speech or transcription models.
var ErrNoAudio = errors.New("provider has no speech or transcription models")

// Speech is synthesized audio.
type Speech struct {
	Audio       []byte
	ContentType string
}

// Transcript is recognized text. Seconds is the audio length when the
// provider reports it, else zero.
type Transcript struct {
	Text    string
	Seconds float64
}

// Speaker turns text into speech (OpenAI-compatible /audio/speech).
type Speaker interface {
	Speak(ctx context.Context, model, voice, format, text string) (Speech, error)
}

// Transcriber turns speech into text (OpenAI-compatible /audio/transcriptions).
type Transcriber interface {
	Transcribe(ctx context.Context, model, filename, contentType string, audio []byte, language string) (Transcript, error)
}

// SpeakerOf returns p's speech client, or ErrNoAudio.
func SpeakerOf(p Provider) (Speaker, error) {
	if s, ok := p.(Speaker); ok {
		return s, nil
	}
	return nil, ErrNoAudio
}

// TranscriberOf returns p's transcription client, or ErrNoAudio.
func TranscriberOf(p Provider) (Transcriber, error) {
	if s, ok := p.(Transcriber); ok {
		return s, nil
	}
	return nil, ErrNoAudio
}

// AudioFormats are the speech formats a page can ask for, with their types.
var AudioFormats = map[string]string{"mp3": "audio/mpeg", "opus": "audio/ogg"}

// maxAudioReply caps what is read back from a provider: ten minutes of speech
// is far below it, a misbehaving server cannot fill memory with more.
const maxAudioReply = 32 << 20

// audio reports whether this client speaks the OpenAI audio API: Yandex and
// GigaChat have their own.
func (p *openAI) audio() bool { return p.kind != YandexGPT && p.kind != GigaChat }

func (p *openAI) Speak(ctx context.Context, model, voice, format, text string) (Speech, error) {
	if !p.audio() {
		return Speech{}, ErrNoAudio
	}
	if format == "" {
		format = "mp3"
	}
	body, _ := json.Marshal(map[string]any{"model": model, "input": text, "voice": voice, "response_format": format})
	var out Speech
	err := p.call(ctx, func(h map[string]string) error {
		resp, err := send(ctx, p.client, func() (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base+"/audio/speech", bytes.NewReader(body))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			for k, v := range h {
				req.Header.Set(k, v)
			}
			return req, nil
		})
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxAudioReply))
		if err != nil {
			return err
		}
		if len(data) == 0 {
			return &ProviderError{Status: 502, Message: "the provider returned no audio"}
		}
		ct := AudioFormats[format]
		if ct == "" {
			ct = resp.Header.Get("Content-Type")
		}
		out = Speech{Audio: data, ContentType: ct}
		return nil
	})
	return out, err
}

func (p *openAI) Transcribe(ctx context.Context, model, filename, contentType string, audio []byte, language string) (Transcript, error) {
	if !p.audio() {
		return Transcript{}, ErrNoAudio
	}
	var out Transcript
	err := p.call(ctx, func(h map[string]string) error {
		resp, err := send(ctx, p.client, func() (*http.Request, error) {
			var buf bytes.Buffer
			w := multipart.NewWriter(&buf)
			_ = w.WriteField("model", model)
			_ = w.WriteField("response_format", "verbose_json")
			if language != "" {
				_ = w.WriteField("language", language)
			}
			hdr := textproto.MIMEHeader{}
			hdr.Set("Content-Disposition", `form-data; name="file"; filename="`+filename+`"`)
			hdr.Set("Content-Type", contentType)
			part, err := w.CreatePart(hdr)
			if err != nil {
				return nil, err
			}
			_, _ = part.Write(audio)
			if err := w.Close(); err != nil {
				return nil, err
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base+"/audio/transcriptions", &buf)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", w.FormDataContentType())
			req.Header.Set("Accept", "application/json")
			for k, v := range h {
				req.Header.Set(k, v)
			}
			return req, nil
		})
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return err
		}
		var res struct {
			Text     string  `json:"text"`
			Duration float64 `json:"duration"`
		}
		if json.Unmarshal(raw, &res) != nil {
			// Some servers answer in plain text whatever was asked.
			res.Text = string(raw)
		}
		out = Transcript{Text: strings.TrimSpace(res.Text), Seconds: res.Duration}
		return nil
	})
	return out, err
}
