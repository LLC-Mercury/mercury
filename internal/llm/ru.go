package llm

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// ---- YandexGPT (Yandex AI Studio, OpenAI-compatible API) ----

// yandexFallback is offered when the model list is unavailable to the key.
var yandexFallback = []string{"aliceai-llm", "aliceai-llm-flash", "yandexgpt-5-pro", "yandexgpt-5.1"}

// yandexHeaders signs with an API key ("Api-Key …") or an IAM token, which
// starts with "t1.". The folder pays for the requests.
func yandexHeaders(key, folder string) map[string]string {
	key = strings.TrimSpace(key)
	auth := "Api-Key " + strings.TrimSpace(strings.TrimPrefix(key, "Api-Key "))
	if strings.HasPrefix(key, "t1.") || strings.HasPrefix(key, "Bearer ") {
		auth = "Bearer " + strings.TrimSpace(strings.TrimPrefix(key, "Bearer "))
	}
	return map[string]string{"Authorization": auth, "OpenAI-Project": strings.TrimSpace(folder)}
}

func (p *openAI) yandexModels(ctx context.Context) ([]Model, error) {
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	h, _ := p.headers(ctx, false)
	err := getJSON(ctx, p.client, p.base+"/models", h, &out)
	var pe *ProviderError
	if err != nil && (!errors.As(err, &pe) || (pe.Status != 404 && pe.Status != 405 && pe.Status != 501)) {
		return nil, err
	}
	models := []Model{}
	for _, m := range out.Data {
		if id, ok := yandexShort(m.ID); ok && isChatID(id) {
			models = append(models, Model{ID: id})
		}
	}
	if len(models) > 0 {
		sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
		return models, nil
	}
	// No list for this key: prove the key with a one-token answer instead.
	if _, err := p.Stream(ctx, Request{
		Model:    "yandexgpt-5.1",
		Messages: []Message{{Role: "user", Content: "ping"}},
		Params:   Params{MaxTokens: 1},
	}, func(string) error { return nil }); err != nil {
		return nil, err
	}
	for _, id := range yandexFallback {
		models = append(models, Model{ID: id})
	}
	return models, nil
}

// yandexShort turns "gpt://<folder>/yandexgpt-5.1/latest" into "yandexgpt-5.1";
// embedding (emb://) and image (art://) models are not chat models.
func yandexShort(id string) (string, bool) {
	scheme, rest, ok := strings.Cut(id, "://")
	if !ok {
		return id, id != ""
	}
	if scheme != "gpt" {
		return "", false
	}
	_, model, ok := strings.Cut(rest, "/")
	if !ok || model == "" {
		return "", false
	}
	return strings.TrimSuffix(model, "/latest"), true
}

// ---- GigaChat (Sber) ----

// gigaOAuthURL issues 30-minute access tokens for an authorization key.
var gigaOAuthURL = "https://ngw.devices.sberbank.ru:9443/api/v2/oauth"

type gigaTok struct {
	value string
	exp   time.Time
}

var (
	gigaMu     sync.Mutex
	gigaTokens = map[[32]byte]gigaTok{}
)

// gigaAuthKey accepts the authorization key from the GigaChat cabinet, with or
// without "Basic ", or a raw "client_id:client_secret" pair.
func gigaAuthKey(key string) string {
	key = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(key), "Basic "))
	if strings.Contains(key, ":") { // base64 never contains ':'
		return base64.StdEncoding.EncodeToString([]byte(key))
	}
	return key
}

// gigaToken returns a cached access token, asking for a new one when it is
// about to expire or when fresh is set. Tokens are shared by every request
// made with the same key, so a busy assistant does not sign in on each message.
func gigaToken(ctx context.Context, client *http.Client, key, scope string, fresh bool) (string, error) {
	authKey := gigaAuthKey(key)
	id := sha256.Sum256([]byte(gigaOAuthURL + "\x00" + scope + "\x00" + authKey))
	gigaMu.Lock()
	defer gigaMu.Unlock()
	now := time.Now()
	if t, ok := gigaTokens[id]; ok && !fresh && t.exp.Sub(now) > time.Minute {
		return t.value, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	form := url.Values{"scope": {strings.TrimSpace(scope)}}.Encode()
	resp, err := send(ctx, client, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, gigaOAuthURL, strings.NewReader(form))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("RqUID", uuid.NewString())
		req.Header.Set("Authorization", "Basic "+authKey)
		return req, nil
	})
	if err != nil {
		var pe *ProviderError
		if errors.As(err, &pe) && pe.Status == 400 {
			pe.Status = 401 // a key that cannot be decoded, or a scope it does not have
		}
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresAt   int64  `json:"expires_at"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil || out.AccessToken == "" {
		return "", &ProviderError{Status: 502, Message: "GigaChat did not return an access token"}
	}
	exp := now.Add(29 * time.Minute)
	switch {
	case out.ExpiresAt > 1e12: // milliseconds
		exp = time.UnixMilli(out.ExpiresAt)
	case out.ExpiresAt > 0:
		exp = time.Unix(out.ExpiresAt, 0)
	}
	for k, t := range gigaTokens {
		if now.After(t.exp) {
			delete(gigaTokens, k)
		}
	}
	gigaTokens[id] = gigaTok{value: out.AccessToken, exp: exp}
	return out.AccessToken, nil
}
