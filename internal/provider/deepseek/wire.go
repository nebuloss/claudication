package deepseek

import (
	"encoding/json"
	"fmt"
	"net/http"

	"claudication/internal/provider"
	"claudication/internal/provider/messages"
)

// ID is the provider name accounts are stored under, and models.dev's for
// the same provider.
const ID = "deepseek"

// BaseURL is DeepSeek's API. Messages are under /anthropic (MessagesPath);
// the account endpoints are at the root.
const BaseURL = "https://api.deepseek.com"

// MessagesPath is where every request is sent, whatever route it came in on.
const MessagesPath = "/anthropic/v1/messages"

// Provider is DeepSeek, as the relay sees it.
type Provider struct{}

var _ provider.Wire = Provider{}

// ID implements provider.Wire.
func (Provider) ID() string { return ID }

// BaseURL implements provider.Wire.
func (Provider) BaseURL() string { return BaseURL }

// Authorize implements provider.Wire: the account's key, as a bearer token,
// which DeepSeek takes over an x-api-key when both are sent. The client's
// own credential is already gone (the relay drops it), and an
// anthropic-version it named is left: DeepSeek ignores it.
func (Provider) Authorize(out *http.Request, c provider.Credential) {
	out.Header.Set("Authorization", "Bearer "+c.Token)
}

// Meter implements provider.Wire: a Messages answer.
func (Provider) Meter(contentType string, into provider.Reading) provider.Meter {
	return messages.Meter(contentType, into)
}

// Event implements provider.Wire: the Messages stream's events.
func (Provider) Event(name []byte) provider.EventKind { return messages.Event(name) }

// Inspect implements provider.Wire. A refusal says nothing the pool acts on
// beyond its status: an empty balance is a 402, which the pool sits the
// account out for (pool.ClassifyStatus), and the balance itself is polled.
func (Provider) Inspect(int, http.Header, []byte) provider.Verdict { return provider.Verdict{} }

// ModelsRequest implements provider.Wire: the list at the root, the one the
// documentation gives. It takes no paging.
func (Provider) ModelsRequest(string, provider.Credential) (string, string, []byte) {
	return http.MethodGet, "/models", nil
}

// listedModel is one entry of GET /models, as documented.
type listedModel struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	ContextWindow   int    `json:"context_window"`
	MaxOutputTokens int    `json:"max_output_tokens"`
}

// ModelList implements provider.Wire: DeepSeek's OpenAI-shaped list, in the
// gateway's shape, in the list's order.
func (Provider) ModelList(body []byte) ([]byte, error) {
	var in struct {
		Data []listedModel `json:"data"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, fmt.Errorf("read the DeepSeek model list: %w", err)
	}
	data := make([]map[string]any, 0, len(in.Data))
	for _, m := range in.Data {
		if m.ID == "" {
			continue
		}
		e := map[string]any{"type": "model", "id": m.ID, "provider": ID}
		if m.Name != "" {
			e["display_name"] = m.Name
		}
		if m.ContextWindow > 0 {
			e["max_input_tokens"] = m.ContextWindow
		}
		data = append(data, e)
	}
	return json.Marshal(map[string]any{"data": data})
}
