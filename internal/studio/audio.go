package studio

import (
	"context"
	"database/sql"
	"errors"
	"math"

	"mercury/internal/llm"
)

// AudioModel names a speech model of an orbit's provider.
type AudioModel struct {
	CredentialID string
	Model        string
	Voice        string
	Format       string
}

// MaxSpeechRunes caps the text of one read-aloud request.
const MaxSpeechRunes = 4000

// ErrTooLong means a text is longer than MaxSpeechRunes.
var ErrTooLong = errors.New("the text is too long to read aloud")

// ErrNoAudioModel means the provider key cannot do speech.
var ErrNoAudioModel = errors.New("this provider has no speech models")

// voiceSource is where speech spend is listed next to chat, API and library.
const voiceSource = "voice"

// Speak reads text aloud with the app's speech model. The cost is the model's
// "input" price per million characters, entered like any other price: no
// provider publishes one, so it stays unpriced until someone sets it.
func (s *Service) Speak(ctx context.Context, orbitID, appID string, m AudioModel, text string) (llm.Speech, error) {
	n := len([]rune(text))
	if n == 0 {
		return llm.Speech{}, validation("text", "required", "required")
	}
	if n > MaxSpeechRunes {
		return llm.Speech{}, ErrTooLong
	}
	if err := s.checkBudget(ctx, orbitID); err != nil {
		return llm.Speech{}, err
	}
	p, err := s.provider(ctx, orbitID, m.CredentialID)
	if err != nil {
		return llm.Speech{}, err
	}
	sp, err := llm.SpeakerOf(p)
	if err != nil {
		return llm.Speech{}, ErrNoAudioModel
	}
	out, err := sp.Speak(ctx, m.Model, m.Voice, m.Format, text)
	if err != nil {
		return llm.Speech{}, classifyAudio(err)
	}
	s.chargeAudio(ctx, orbitID, appID, m, llm.Usage{InputTokens: n})
	return out, nil
}

// Transcribe turns recorded speech into text. Its price is the model's
// "input" price per million seconds of audio; when the provider does not say
// how long the audio was, the caller's estimate is used.
func (s *Service) Transcribe(ctx context.Context, orbitID, appID string, m AudioModel, filename, contentType string,
	audio []byte, language string, estimateSeconds float64) (string, error) {
	if len(audio) == 0 {
		return "", validation("audio", "required", "required")
	}
	if err := s.checkBudget(ctx, orbitID); err != nil {
		return "", err
	}
	p, err := s.provider(ctx, orbitID, m.CredentialID)
	if err != nil {
		return "", err
	}
	tr, err := llm.TranscriberOf(p)
	if err != nil {
		return "", ErrNoAudioModel
	}
	res, err := tr.Transcribe(ctx, m.Model, filename, contentType, audio, language)
	if err != nil {
		return "", classifyAudio(err)
	}
	secs := res.Seconds
	if secs <= 0 {
		secs = estimateSeconds
	}
	s.chargeAudio(ctx, orbitID, appID, m, llm.Usage{InputTokens: int(math.Ceil(secs))})
	return res.Text, nil
}

func classifyAudio(err error) error {
	if errors.Is(err, llm.ErrNoAudio) {
		return ErrNoAudioModel
	}
	return classify(err)
}

func (s *Service) chargeAudio(ctx context.Context, orbitID, appID string, m AudioModel, u llm.Usage) {
	cost, priced := s.costOf(ctx, m.CredentialID, m.Model, u)
	save := context.WithoutCancel(ctx)
	// The audio is already made: a failed bookkeeping write must not lose it.
	_ = s.db.TxCommitted(save, func(tx *sql.Tx) error {
		return recordUsage(save, tx, orbitID, month(s.now()), appID, voiceSource, u, cost, priced)
	})
}
