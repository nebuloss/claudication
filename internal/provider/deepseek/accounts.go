package deepseek

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"claudication/internal/anthropicwire"
	"claudication/internal/oauth"
	"claudication/internal/provider"
)

// Accounts is a DeepSeek API key, as the pool, the usage poller and the
// admin screens see it.
type Accounts struct{}

var (
	_ provider.Accounts = Accounts{}
	_ provider.KeyLogin = Accounts{}
)

// ID implements provider.Accounts.
func (Accounts) ID() string { return ID }

// neverExpires is the expiry a key is stored with: a key has none, and the
// pool refreshes a token only as its expiry nears, so one that nothing will
// reach is a key the pool leaves alone.
var neverExpires = time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC)

// ErrKeyRefused is a key DeepSeek did not accept.
var ErrKeyRefused = errors.New("DeepSeek refused that key")

// Connect implements provider.KeyLogin: the key is tried on the balance,
// which costs nothing, and is known by a fingerprint of itself — the same
// key added twice is one account, and nothing else about it names anyone.
func (Accounts) Connect(ctx context.Context, c *http.Client, key string) (oauth.Result, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return oauth.Result{}, fmt.Errorf("%w: it is empty", ErrKeyRefused)
	}
	if _, err := balance(ctx, c, key); err != nil {
		return oauth.Result{}, err
	}
	sum := sha256.Sum256([]byte(key))
	tail := key
	if len(tail) > 4 {
		tail = tail[len(tail)-4:]
	}
	return oauth.Result{
		AccessToken: key,
		ExpiresAt:   neverExpires,
		AccountUUID: "key-" + hex.EncodeToString(sum[:8]),
		Email:       "DeepSeek key …" + tail,
	}, nil
}

// Refresh implements provider.Accounts. A key is not refreshed: the pool
// asks only after a 401, which for a key means it was revoked, and the
// account then asks for a new one.
func (Accounts) Refresh(context.Context, *http.Client, string) (oauth.Result, error) {
	return oauth.Result{}, fmt.Errorf("%w: a DeepSeek API key is not refreshed; add a new key", oauth.ErrInvalidGrant)
}

// Revoke implements provider.Accounts. A key is revoked at
// platform.deepseek.com, which has no endpoint for it.
func (Accounts) Revoke(context.Context, *http.Client, string) error { return nil }

// balanceInfo is one currency's balance, as GET /user/balance documents it:
// amounts as strings.
type balanceInfo struct {
	Currency        string `json:"currency"`
	TotalBalance    string `json:"total_balance"`
	GrantedBalance  string `json:"granted_balance"`
	ToppedUpBalance string `json:"topped_up_balance"`
}

type balanceAnswer struct {
	IsAvailable  bool          `json:"is_available"`
	BalanceInfos []balanceInfo `json:"balance_infos"`
}

// balance reads the account's balance with key.
func balance(ctx context.Context, c *http.Client, key string) (balanceAnswer, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, BaseURL+"/user/balance", nil)
	if err != nil {
		return balanceAnswer{}, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return balanceAnswer{}, fmt.Errorf("read the DeepSeek balance: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return balanceAnswer{}, fmt.Errorf("read the DeepSeek balance: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return balanceAnswer{}, fmt.Errorf("%w: %s", ErrKeyRefused, said(raw))
	}
	if resp.StatusCode != http.StatusOK {
		return balanceAnswer{}, fmt.Errorf("the DeepSeek balance returned %d: %s", resp.StatusCode, said(raw))
	}
	var b balanceAnswer
	if err := json.Unmarshal(raw, &b); err != nil {
		return balanceAnswer{}, fmt.Errorf("read the DeepSeek balance: %w", err)
	}
	return b, nil
}

// Usage implements provider.Accounts: the balance, where a subscription has
// windows. It has none; Limited is DeepSeek saying it will not serve, and
// the balances are kept as the account's rows (Limits).
func (Accounts) Usage(ctx context.Context, c *http.Client, cred provider.Credential) (provider.Quota, error) {
	b, err := balance(ctx, c, cred.Token)
	if err != nil {
		return provider.Quota{}, err
	}
	detail, err := json.Marshal(b)
	if err != nil {
		return provider.Quota{}, err
	}
	return provider.Quota{Limited: !b.IsAvailable, Detail: string(detail), At: time.Now()}, nil
}

// Limits implements provider.Accounts: a row per currency held, the money
// left as a figure. Critical when DeepSeek will not serve, or when the
// account holds nothing.
func (Accounts) Limits(detail string) []provider.Limit {
	if detail == "" {
		return nil
	}
	var b balanceAnswer
	if json.Unmarshal([]byte(detail), &b) != nil {
		return nil
	}
	out := make([]provider.Limit, 0, len(b.BalanceInfos))
	for _, info := range b.BalanceInfos {
		total, _ := strconv.ParseFloat(info.TotalBalance, 64)
		severity := "normal"
		if !b.IsAvailable || total <= 0 {
			severity = "critical"
		}
		out = append(out, provider.Limit{
			Title:    "Balance",
			Kind:     "balance",
			Severity: severity,
			IsActive: true,
			Amount:   strings.TrimSpace(info.TotalBalance + " " + info.Currency),
		})
	}
	return out
}

// probeModel is the model a test asks when none is named: the cheaper one.
const probeModel = "deepseek-flash"

// Probe implements provider.Accounts: the smallest Messages request, with
// thinking off so it answers at once.
func (Accounts) Probe(ctx context.Context, c *http.Client, cred provider.Credential, model string) provider.ProbeResult {
	if model == "" {
		model = probeModel
	}
	body, err := json.Marshal(map[string]any{
		"model":      model,
		"max_tokens": 16,
		"thinking":   map[string]string{"type": "disabled"},
		"messages":   []map[string]any{{"role": "user", "content": "Reply with the single word: pong"}},
	})
	if err != nil {
		return provider.ProbeResult{Error: fmt.Sprintf("encode probe request: %v", err)}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, BaseURL+MessagesPath, bytes.NewReader(body))
	if err != nil {
		return provider.ProbeResult{Error: fmt.Sprintf("build probe request: %v", err)}
	}
	Provider{}.Authorize(req, cred)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	started := time.Now()
	resp, err := c.Do(req)
	if err != nil {
		return provider.ProbeResult{LatencyMS: time.Since(started).Milliseconds(), Error: fmt.Sprintf("request failed: %v", err)}
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	out := provider.ProbeResult{
		Status:    resp.StatusCode,
		LatencyMS: time.Since(started).Milliseconds(),
		RequestID: resp.Header.Get("x-ds-trace-id"),
	}
	if readErr != nil {
		out.Error = fmt.Sprintf("read response: %v", readErr)
		return out
	}
	if resp.StatusCode != http.StatusOK {
		out.Error = clip(strings.TrimSpace(string(raw)), 2000)
		return out
	}
	var msg anthropicwire.Message
	if err := json.Unmarshal(raw, &msg); err != nil {
		out.Error = fmt.Sprintf("decode response: %v", err)
		return out
	}
	var reply strings.Builder
	for _, b := range msg.Content {
		if b.Type == "text" {
			reply.WriteString(b.Text)
		}
	}
	out.OK = true
	out.Model = msg.Model
	out.StopReason = msg.StopReason
	out.InputTokens = msg.Usage.InputTokens
	out.OutputTokens = msg.Usage.OutputTokens
	out.Reply = strings.TrimSpace(reply.String())
	return out
}

// errorType is the inner type of an Anthropic-shaped error envelope, which
// DeepSeek's Anthropic endpoint answers with: billing_error for a 402,
// rate_limit_error for a 429.
var errorType = regexp.MustCompile(`"type"\s*:\s*"([a-z_]+)"`)

// ErrorCode implements provider.Accounts: the envelope's own word for the
// failure, as for Claude.
func (Accounts) ErrorCode(status int, body string) string {
	if body == "" {
		return ""
	}
	for _, m := range errorType.FindAllStringSubmatch(body, -1) {
		if m[1] != "error" {
			return m[1]
		}
	}
	if status == 0 {
		return "no_answer"
	}
	return "other"
}

// Refusal implements provider.Accounts: DeepSeek's errors say what they
// mean, as far as is known.
func (Accounts) Refusal(string) string { return "" }

// said is what an error body says, for a person: the message of
// DeepSeek's OpenAI-shaped envelope — "Authentication Fails, Your api key:
// ****0000 is invalid", the key already masked by DeepSeek — or the body
// itself, clipped, when it is not one.
func said(raw []byte) string {
	var env struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Error.Message != "" {
		return clip(env.Error.Message, 300)
	}
	return clip(strings.TrimSpace(string(raw)), 300)
}

func clip(s string, max int) string {
	if len(s) > max {
		return s[:max] + "…"
	}
	return s
}
