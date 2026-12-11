// Package deepseek is DeepSeek's API as reached with an API key: where
// requests go and how they are authenticated, how errors are named, the
// account's balance, and the test probe.
//
// It is the one upstream the gateway pays for by the token rather than by a
// subscription, and the one an operator connects by pasting a key
// (provider.KeyLogin) rather than signing in: DeepSeek has no plan an OAuth
// client signs in to. A key is stored where a token is, never refreshed, and
// lives until it is revoked at platform.deepseek.com; a 401 then says so, and
// the account asks for a new key.
//
// # The wire
//
// DeepSeek answers Anthropic Messages at its own address, and every request
// goes there as the caller sent it: a Messages client's bytes unchanged, and
// the other dialects translated into Messages as they are for Claude. The
// answer is read as Anthropic's is (internal/provider/messages). What its
// documentation says, read on 2026-12-11 (api-docs.deepseek.com, guides/
// anthropic_api and api/create-message) — read, not yet measured:
//
//	address        https://api.deepseek.com/anthropic/v1/messages
//	credential     x-api-key or Authorization: Bearer; Bearer wins when both
//	               are sent. anthropic-version and anthropic-beta are ignored
//	               (but files-api-2025-04-14, for a file image source).
//	events         Anthropic's names, ping included, no [DONE]; ": keep-alive"
//	               comments while a request waits under load, for up to ten
//	               minutes before inference starts.
//	usage          input_tokens without the cache hits, which are
//	               cache_read_input_tokens; cache_creation_input_tokens is
//	               always 0; the final message_delta's is cumulative.
//	ignored        cache_control, top_k, container, mcp_servers,
//	               service_tier, thinking.budget_tokens,
//	               disable_parallel_tool_use.
//	refused        a tool of type "custom" (422); redacted_thinking,
//	               search_result, server-tool and MCP blocks; a named
//	               tool_choice with thinking on (400).
//	models         a claude-* name is accepted and served by DeepSeek's own
//	               (claude-opus* by deepseek-v4-pro, the rest by
//	               deepseek-flash), answered under the name asked; any other
//	               unknown name is a 400.
//	limits         concurrency per account, not a rate: 2500 for
//	               deepseek-flash, 500 for deepseek-v4-pro, past which a 429.
//	balance        402 when the account has none left.
//
// No repair runs on the way (internal/relay/passes, DeepSeek): none has been
// measured as needed, and the relay's rule is that one is added on a
// measurement, not on a hunch. count_tokens has no path here: DeepSeek
// documents none, and the gateway refuses it saying so.
//
// # The account
//
// The balance (GET /user/balance) is what the accounts screen shows where a
// subscription shows its windows: money left in each currency the account
// holds, and is_available, which is DeepSeek saying whether it will serve.
// The model list is GET /models, on the OpenAI-shaped address; the Anthropic
// one documents none.
package deepseek
