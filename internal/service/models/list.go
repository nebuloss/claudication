// Package models is the gateway's model list: what it serves, under which
// names, with which facts, and which upstream serves each — one answer for
// /v1/models, the admin screens, the configs the admin UI writes and the
// routing of every request.
//
// It owns the four things that answer is made of: the upstream lists, asked
// of each account of each provider (list.go); the public catalogue those
// lists are matched against (catalog.go); the families a client's slots can
// follow — Claude's and ChatGPT's lines, each served per account by the
// newest version that account has (family.go); and the route a requested
// name takes (route.go). From them it says what each client may be offered
// (available.go), the one rule for every surface that offers a model.
//
// A service of its own because two surfaces read it and neither owns it. It
// lived in the gateway, which handed it to the admin API as five separate
// functions; each surface now takes the narrow part of it that it reads.
package models

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"claudication/internal/config"
	"claudication/internal/live"
	"claudication/internal/pool"
	"claudication/internal/provider"
	"claudication/internal/relay"
	"claudication/internal/service/clients"
	"claudication/internal/service/settings"
	"claudication/internal/store"
)

// Store is what the catalogue reads: the accounts it asks, and the clients'
// model names.
type Store interface {
	ListAccounts(ctx context.Context) ([]store.Account, error)
	Account(ctx context.Context, id string) (store.Account, error)
	ClientSlotNamed(ctx context.Context, keyID, name string) (store.ClientSlot, bool, error)
	ClientSlots(ctx context.Context, keyID string) ([]store.ClientSlot, error)
}

// Pool is what the catalogue asks of the account pool: a token to read an
// account's list with, whether any account serves a model now, and the
// accounts that could take a request, for which version of a family each
// would serve (family.go).
type Pool interface {
	AccessToken(ctx context.Context, id string) (string, error)
	Offers(ctx context.Context, provider, model string) bool
	Limited(ctx context.Context, provider, model string) (bool, time.Time)
	Candidates(ctx context.Context, provider string) ([]store.Account, error)
}

// Catalog is the model list and the families over it.
type Catalog struct {
	cfg        *config.Config
	log        *slog.Logger
	store      Store
	pool       Pool
	relays     []*relay.Relay
	httpClient *http.Client
	// modes are each provider's families switch (family.go, Modes), and
	// settings where they and each family's version are kept.
	modes    map[string]*settings.Switch
	settings settings.Store
	// pins are the families set to one version (family.go, Pinned).
	pinMu sync.Mutex
	pins  map[clients.Follow]string

	// What the accounts' lists last said, for the families and the routes;
	// see remember.
	rolesMu sync.Mutex
	// fams are each provider's families, newest first, each with its
	// versions newest first (family.go).
	fams map[string][]family
	// accountLists are the models each account's own list names, by
	// store.ModelKey: which version of a family it serves (Lists).
	accountLists map[string]map[string]bool
	// served is which provider's lists name each model, by store.ModelKey:
	// the route a real model takes. connected are the providers with an
	// account switched on, and unread those of them none of whose lists
	// could be read.
	served    map[string]map[string]bool
	connected map[string]bool
	unread    map[string]bool
	// caps and windows are each provider's models' output caps and context
	// windows, by store.ModelKey, as its list says them (the catalogue's
	// limits over the account's own): what a slot's request has its budget
	// fitted to (OutputCap), and what a family's facts are the smallest of.
	caps    map[string]map[string]int
	windows map[string]map[string]int
	// listed is what the accounts themselves said, the catalogue never:
	// every model a switched-on account of each provider lists, switches or
	// not, in the lists' order and by store.ModelKey. Which of them a client
	// can be offered is read against the accounts as they are now
	// (available.go), since a switch takes effect on the next request and
	// these lists are kept for newestTTL.
	listed   map[string][]listedModel
	newestAt time.Time
	// nextRead is when the lists are read again: newestTTL after a whole
	// read, listRetry after one that missed an account (remember).
	nextRead time.Time
	// hub is told when a list is read from an upstream.
	hub *live.Hub
	// lastLists are each account's last list that could be read: what a
	// read of the model list is answered from (List), and what stands in
	// for an account that cannot be read this time (readLists).
	lastLists map[string][]byte
	// refreshing is closed when the refresh in flight ends; nil when none
	// is (refreshFamilies).
	refreshing chan struct{}

	// The public model catalogue; see catalog.go.
	catalog catalogCache

	// failing is Deps.Failing.
	failing func(accountID, model string) bool
}

// Deps is what a Catalog is built from. Every field is required.
type Deps struct {
	// Config holds the catalogue's address, read on each refresh.
	Config *config.Config
	Log    *slog.Logger
	Store  Store
	// Settings keeps each provider's mode (Modes) and each family's version
	// (Pinned).
	Settings settings.Store
	Pool     Pool
	// Relays are the providers, one relay each, the first the gateway's
	// default: whose wire an account's list is read over, so each
	// provider's address, headers and list shape stay in its own package.
	Relays []*relay.Relay
	// HTTPClient makes the small upstream calls: the lists and the catalogue.
	HTTPClient *http.Client
	// Failing reports whether a model is failing on an account now
	// (internal/service/availability); nil takes none to be.
	Failing func(accountID, model string) bool
}

// New builds a Catalog. Nothing is read until it is asked; the modes hold
// their default until loaded (settings.Load over Modes).
func New(d Deps) *Catalog {
	modes := map[string]*settings.Switch{}
	for _, r := range d.Relays {
		if !hasFamilies(r.Wire.ID()) {
			continue
		}
		modes[r.Wire.ID()] = settings.NewSwitch(d.Settings, ModeSetting(r.Wire.ID()), true)
	}
	return &Catalog{
		cfg: d.Config, log: d.Log, store: d.Store, pool: d.Pool,
		relays: d.Relays, httpClient: d.HTTPClient, modes: modes, settings: d.Settings,
		failing: d.Failing,
	}
}

// relayFor is a provider's relay, or nil for one the gateway does not serve.
func (s *Catalog) relayFor(providerID string) *relay.Relay {
	for _, r := range s.relays {
		if r.Wire.ID() == providerID {
			return r
		}
	}
	return nil
}

// defaultProvider is the provider a name no list knows is sent to: the
// first, Anthropic, where every request went before there was a second.
func (s *Catalog) defaultProvider() string {
	if len(s.relays) == 0 {
		return ""
	}
	return s.relays[0].Wire.ID()
}

// For is the model list one key is offered — /v1/models as that key sees it,
// and what the admin UI writes its client's configs from, so the two cannot
// disagree.
//
// A client that names its own slots is offered those and nothing else, each
// carrying the facts of the model it serves now — for a family, its versions'
// smallest window and output limit, since any of them may serve a request: a
// model on its menu that is refused when picked is worse than one not
// offered. A custom client in direct mode is offered what Offered says.
// Either way only what is available to the client now (available.go): a slot
// whose binding has become unavailable is left out until it is rebound, and
// before the first sign-in a client is offered nothing.
//
// Every provider's models are in it, and every client-facing API reaches
// every provider; a ChatGPT one carries "provider": "openai", and so does a
// slot serving one, which is how a reader tells them apart.
func (s *Catalog) For(ctx context.Context, key store.APIKey) ([]byte, error) {
	if !key.NamesSlots() && key.ClientType != "" {
		return s.Offered(ctx, key.ModelsOff)
	}
	body, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	if !key.NamesSlots() {
		// The gateway's own key is no client: it is offered the list as it
		// stands, less what it may not use, and the request says what it gets.
		if len(key.ModelsOff) > 0 {
			body = modelsAllowedFor(body, key)
		}
		return body, nil
	}
	slots, err := s.store.ClientSlots(ctx, key.ID)
	if err != nil {
		return nil, err
	}
	var entries []virtualEntry
	own := map[string]bool{}
	for _, sl := range slots {
		c, why := s.Resolve(ctx, key.ModelsOff, store.Binding{Model: sl.Model, Follows: sl.Follows})
		if why != "" {
			continue
		}
		entries = append(entries, s.virtual(sl.Name, sl.Name, c, sl.Slot))
		own[sl.Name] = true
	}
	if len(entries) > 0 {
		body = withVirtual(body, entries)
	}
	return onlyModels(body, own), nil
}

// Offered is the model list a custom client in direct mode is offered, the
// ids it may name: what is available to it (Available) — each family as one
// entry under its id (claude-opus), with its versions' smallest limits, in
// a provider offered by family; each model otherwise.
func (s *Catalog) Offered(ctx context.Context, off Off) ([]byte, error) {
	body, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	keep := map[string]bool{}
	var entries []virtualEntry
	for _, c := range s.Available(ctx, off) {
		keep[c.Model] = true
		if c.Follows != "" {
			entries = append(entries, s.virtual(c.Model, c.Title, c, ""))
		}
	}
	if len(entries) > 0 {
		body = withVirtual(body, entries)
	}
	return onlyModels(body, keep), nil
}

// virtual is a name serving c, as a model list shows it: the facts of the
// model it serves, and for a family its versions' smallest limits.
func (s *Catalog) virtual(id, title string, c Choice, slot string) virtualEntry {
	e := virtualEntry{ID: id, DisplayName: title, Serving: c.Serving, Slot: slot, Follows: c.Follows}
	// A client's own name is new today; a family offered as one is as old
	// as the version it serves, which its entry keeps.
	if slot != "" || c.Follows == "" {
		e.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if len(c.Versions) > 1 {
		s.rolesMu.Lock()
		e.Window = smallest(s.windows[c.Provider], c.Versions)
		e.Output = smallest(s.caps[c.Provider], c.Versions)
		s.rolesMu.Unlock()
	}
	return e
}

// virtualEntry is a client's model name as a model list shows it. The entry
// is the serving model's own, with the id and name changed — so its context
// window, output limit and capabilities are the real ones, and a client
// sizing its requests from the list sizes them right — plus fields of the
// gateway's, which clients ignore and the admin UI and config writer read.
type virtualEntry struct {
	ID          string
	DisplayName string
	CreatedAt   string
	Serving     string
	// Slot is the slot it fills, for the config writer.
	Slot string
	// Follows is the family it serves, when it serves one.
	Follows clients.Follow
	// Window and Output replace the serving model's limits when set: a
	// family's smallest, over the versions that may serve it.
	Window, Output int
}

// newestTTL is how long the families and who serves what are remembered.
// The lists come from the upstreams, once per account, and a model is
// released every few months; a request should not wait on them.
const newestTTL = 10 * time.Minute

// listRetry is how soon a read that missed an account is tried again: the
// account's last list stood in for it, which may say a model it has since
// gained or lost.
const listRetry = time.Minute

// refreshWait bounds a refresh run in the background, on its own clock: the
// request that found the lists stale does not wait on it, and its deadline
// — /v1/models answers inside the client's 3-second budget — would cut the
// read short and leave the later accounts unread.
const refreshWait = 30 * time.Second

// remembered is what one read of every provider's list found, for remember
// to keep.
type remembered struct {
	fams         map[string][]family
	accountLists map[string]map[string]bool
	served       map[string]map[string]bool
	caps         map[string]map[string]int
	windows      map[string]map[string]int
	connected    map[string]bool
	unread       map[string]bool
	listed       map[string][]listedModel
}

// listedModel is one model an account offers, as a binding menu names it.
type listedModel struct {
	ID, Name string
	// What orders a family's versions (family.go, newer).
	at       string
	priority *int
	// family is the family word the list gave the model, when named: the
	// provider read it off what the upstream says the model is (family.go,
	// familyOf).
	family string
	named  bool
}

// rememberAccounts notes what one provider's accounts said themselves: every
// model any of them lists, switches or not, first account first; which
// account lists which; and the families over them.
//
// The families are read here, off the accounts' own lists, and not off the
// gateway's merged list: that one leaves out what is switched off on every
// account, and before any account is connected it is the public catalogue.
// A family is what some connected account lists, and which version of it an
// account serves is its switches' to say (pool.Best), at request time.
func (m *remembered) rememberAccounts(providerID string, lists [][]byte, accounts []store.Account) {
	if m.listed == nil {
		m.listed = map[string][]listedModel{}
	}
	if m.accountLists == nil {
		m.accountLists = map[string]map[string]bool{}
	}
	if m.fams == nil {
		m.fams = map[string][]family{}
	}
	seen := map[string]bool{}
	var out []listedModel
	for i, l := range lists {
		own := map[string]bool{}
		for _, e := range listEntries(l) {
			k := store.ModelKey(e.ID)
			own[k] = true
			if !seen[k] {
				seen[k] = true
				out = append(out, e)
			}
		}
		m.accountLists[accounts[i].ID] = own
	}
	m.listed[providerID] = out
	entries := make([]versioned, 0, len(out))
	for i, e := range out {
		v := versioned{id: e.ID, at: e.at, version: versionOf(e.ID), seen: i,
			fam: listedFamily(providerID, e.family), named: e.named}
		if e.priority != nil {
			v.priority, v.ranked = *e.priority, true
		}
		entries = append(entries, v)
	}
	m.fams[providerID] = familiesOf(providerID, entries)
}

// listEntries are a model list's real models, as listed.
func listEntries(list []byte) []listedModel {
	var l struct {
		Data []struct {
			ID          string  `json:"id"`
			DisplayName string  `json:"display_name"`
			CreatedAt   string  `json:"created_at"`
			Priority    *int    `json:"priority"`
			Virtual     bool    `json:"virtual"`
			Family      *string `json:"family"`
		} `json:"data"`
	}
	if json.Unmarshal(list, &l) != nil {
		return nil
	}
	out := make([]listedModel, 0, len(l.Data))
	for _, e := range l.Data {
		if e.ID != "" && !e.Virtual {
			m := listedModel{ID: e.ID, Name: e.DisplayName, at: e.CreatedAt, priority: e.Priority}
			if e.Family != nil {
				m.family, m.named = *e.Family, true
			}
			out = append(out, m)
		}
	}
	return out
}

// rememberProvider notes what one provider's list says: which models it
// serves, and each one's limits.
func (m *remembered) rememberProvider(providerID string, list []byte) {
	var l struct {
		Data []struct {
			ID        string `json:"id"`
			Virtual   bool   `json:"virtual"`
			MaxTokens int    `json:"max_tokens"`
			MaxInput  int    `json:"max_input_tokens"`
		} `json:"data"`
	}
	if json.Unmarshal(list, &l) != nil {
		return
	}
	if m.served == nil {
		m.served = map[string]map[string]bool{}
		m.caps = map[string]map[string]int{}
		m.windows = map[string]map[string]int{}
	}
	ids := map[string]bool{}
	caps := map[string]int{}
	windows := map[string]int{}
	for _, e := range l.Data {
		if e.Virtual || e.ID == "" {
			continue
		}
		k := store.ModelKey(e.ID)
		ids[k] = true
		if e.MaxTokens > 0 {
			caps[k] = e.MaxTokens
		}
		if e.MaxInput > 0 {
			windows[k] = e.MaxInput
		}
	}
	m.served[providerID] = ids
	m.caps[providerID] = caps
	m.windows[providerID] = windows
}

// remember keeps what a read of the lists found. A read that found no list at
// all keeps what the last one did, and only says which providers could not be
// read — what ProviderOf guesses for — and is not counted as fresh. Neither
// is one that missed an account (partial), whose last list stood in for it:
// both are tried again after listRetry, not newestTTL.
func (s *Catalog) remember(m remembered, read, partial bool) {
	s.rolesMu.Lock()
	defer s.rolesMu.Unlock()
	s.unread, s.connected = m.unread, m.connected
	now := time.Now()
	if !read || partial {
		s.nextRead = now.Add(listRetry)
	} else {
		s.nextRead = now.Add(newestTTL)
	}
	if !read {
		return
	}
	// A provider that could not be read this time keeps what it last said,
	// so one upstream's bad minute does not empty its families.
	keep := func(dst *map[string]map[string]int, old map[string]map[string]int, p string) {
		if v, ok := old[p]; ok {
			if *dst == nil {
				*dst = map[string]map[string]int{}
			}
			(*dst)[p] = v
		}
	}
	for p, unread := range m.unread {
		if !unread {
			continue
		}
		if old, ok := s.served[p]; ok {
			if m.served == nil {
				m.served = map[string]map[string]bool{}
			}
			m.served[p] = old
		}
		keep(&m.caps, s.caps, p)
		keep(&m.windows, s.windows, p)
		if old, ok := s.listed[p]; ok {
			if m.listed == nil {
				m.listed = map[string][]listedModel{}
			}
			m.listed[p] = old
		}
		if old, ok := s.fams[p]; ok {
			if m.fams == nil {
				m.fams = map[string][]family{}
			}
			m.fams[p] = old
		}
	}
	// So does an account whose own list could not be read this time, for
	// which version of a family it serves.
	for id, l := range s.accountLists {
		if _, ok := m.accountLists[id]; !ok {
			if m.accountLists == nil {
				m.accountLists = map[string]map[string]bool{}
			}
			m.accountLists[id] = l
		}
	}
	s.fams, s.served, s.accountLists = m.fams, m.served, m.accountLists
	s.caps, s.windows = m.caps, m.windows
	s.listed = m.listed
	s.newestAt = now
}

// refreshFamilies re-reads the model lists when what was remembered is stale.
//
// One read at a time, in the background, on its own clock (refreshWait):
// every request that found the lists stale used to read them all itself,
// each with its own request's deadline, and waited for them before it was
// sent. Now a caller goes on with what was last read while the one refresh
// runs. Only a gateway that has read nothing yet waits for it, as long as
// its own context allows, since it has nothing else to go on.
func (s *Catalog) refreshFamilies(ctx context.Context) {
	s.rolesMu.Lock()
	if time.Now().Before(s.nextRead) {
		s.rolesMu.Unlock()
		return
	}
	never := s.newestAt.IsZero()
	done := s.refreshing
	if done == nil {
		done = make(chan struct{})
		s.refreshing = done
		go s.refresh(done)
	}
	s.rolesMu.Unlock()
	if !never {
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// refresh is the background read refreshFamilies starts: the one place, with
// Fresh, the upstreams' lists are read again once an account has one.
func (s *Catalog) refresh(done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), refreshWait)
	defer cancel()
	if _, err := s.list(ctx, true); err != nil {
		s.log.Debug("model lists unreadable", "err", err)
	}
	s.rolesMu.Lock()
	s.refreshing = nil
	s.rolesMu.Unlock()
	close(done)
}

// OutputCap is the most a model of a provider can write in one answer, as
// the model list last said it, and 0 when it did not say: what a request
// naming a slot has its output budget fitted to (internal/relay/passes,
// FitMaxTokens) — for a family, per attempt, the version the account serves.
//
// Read from what the lists last said, stale or not, and not refreshed for
// it: a model's cap changes with a release, every few months, and a request
// for a Claude model must not wait on a round of model lists to learn it
// (ProviderOf says the same). Only a gateway that has read no list since it
// started reads them now, once, so its first request after a restart is
// fitted like the rest.
func (s *Catalog) OutputCap(ctx context.Context, provider, model string) int {
	s.rolesMu.Lock()
	never := s.newestAt.IsZero()
	s.rolesMu.Unlock()
	if never {
		s.refreshFamilies(ctx)
	}
	s.rolesMu.Lock()
	defer s.rolesMu.Unlock()
	return s.caps[provider][store.ModelKey(model)]
}

// smallest is the least of a provider's limit over models, 0 when none says
// one: a family's facts, which every version that may serve it must fit.
func smallest(limits map[string]int, models []string) int {
	least := 0
	for _, m := range models {
		if v := limits[store.ModelKey(m)]; v > 0 && (least == 0 || v < least) {
			least = v
		}
	}
	return least
}

// withVirtual puts the virtual models at the top of a model list, dropping a
// real entry whose id one of them takes over. A list it cannot read is
// returned as it was.
func withVirtual(body []byte, entries []virtualEntry) []byte {
	var list map[string]json.RawMessage
	if err := json.Unmarshal(body, &list); err != nil {
		return body
	}
	var data []json.RawMessage
	if err := json.Unmarshal(list["data"], &data); err != nil {
		return body
	}
	real := map[string]json.RawMessage{}
	for _, m := range data {
		var model struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(m, &model) == nil {
			real[store.ModelKey(model.ID)] = m
		}
	}
	taken := map[string]bool{}
	merged := make([]json.RawMessage, 0, len(entries)+len(data))
	for _, e := range entries {
		fields := map[string]any{"type": "model"}
		if base, ok := real[store.ModelKey(e.Serving)]; ok {
			_ = json.Unmarshal(base, &fields)
		}
		fields["id"] = e.ID
		fields["display_name"] = e.DisplayName
		if e.CreatedAt != "" {
			fields["created_at"] = e.CreatedAt
		}
		fields["virtual"] = true
		fields["serving"] = e.Serving
		if e.Slot != "" {
			fields["slot"] = e.Slot
		}
		if e.Follows != "" {
			fields["follows"] = e.Follows
		}
		if e.Window > 0 {
			fields["max_input_tokens"] = e.Window
		}
		if e.Output > 0 {
			fields["max_tokens"] = e.Output
		}
		raw, err := json.Marshal(fields)
		if err != nil {
			return body
		}
		taken[store.ModelKey(e.ID)] = true
		merged = append(merged, raw)
	}
	for _, m := range data {
		var model struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(m, &model) == nil && taken[store.ModelKey(model.ID)] {
			continue
		}
		merged = append(merged, m)
	}
	encoded, err := json.Marshal(merged)
	if err != nil {
		return body
	}
	list["data"] = encoded
	// The page now starts with a virtual model; first_id has to say so for a
	// client that pages by it.
	if _, ok := list["first_id"]; ok {
		if first, err := json.Marshal(entries[0].ID); err == nil {
			list["first_id"] = first
		}
	}
	out, err := json.Marshal(list)
	if err != nil {
		return body
	}
	return out
}

// onlyModels is a model list with only the entries whose ids are in keep. A
// list it cannot read is returned with nothing in it: what it would have
// offered is refused anyway.
func onlyModels(body []byte, keep map[string]bool) []byte {
	var list map[string]json.RawMessage
	if err := json.Unmarshal(body, &list); err != nil {
		return []byte(`{"data":[],"has_more":false}`)
	}
	var data []json.RawMessage
	_ = json.Unmarshal(list["data"], &data)
	kept := make([]json.RawMessage, 0, len(keep))
	var ids []string
	for _, m := range data {
		var model struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(m, &model) == nil && keep[model.ID] {
			kept = append(kept, m)
			ids = append(ids, model.ID)
		}
	}
	set := func(field string, v any) {
		if raw, err := json.Marshal(v); err == nil {
			list[field] = raw
		}
	}
	set("data", kept)
	set("has_more", false)
	if len(ids) > 0 {
		set("first_id", ids[0])
		set("last_id", ids[len(ids)-1])
	} else {
		delete(list, "first_id")
		delete(list, "last_id")
	}
	out, err := json.Marshal(list)
	if err != nil {
		return body
	}
	return out
}

// modelsAllowedFor drops from a model list the models a key is kept off. A
// list it cannot read is returned as it was: the request still enforces.
func modelsAllowedFor(body []byte, key store.APIKey) []byte {
	var list map[string]json.RawMessage
	if err := json.Unmarshal(body, &list); err != nil {
		return body
	}
	var data []json.RawMessage
	if err := json.Unmarshal(list["data"], &data); err != nil {
		return body
	}
	kept := make([]json.RawMessage, 0, len(data))
	for _, m := range data {
		var model struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(m, &model) == nil && !key.Allows(model.ID) {
			continue
		}
		kept = append(kept, m)
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		return body
	}
	list["data"] = encoded
	out, err := json.Marshal(list)
	if err != nil {
		return body
	}
	return out
}

// List is the models this gateway serves: one answer for /v1/models,
// the admin UI and the configs it writes alike.
//
// The union of what each account able to serve lists, less what is switched
// off on that account, every provider's in turn. Per account, because
// subscriptions differ: a model only the second account's plan has is still a
// model the gateway serves, and asking only the first would leave it out. And
// less the switches, because a model off everywhere is one a client would
// only meet as a refusal; clients that build their menus from this list —
// Claude Code, and the configs the admin UI writes from it — leave it out
// instead.
//
// One upstream call per account, all at once, each for its whole list: a
// client's paging asked of every account separately would page nothing it
// could follow, so the answer is always all of it. An account whose list
// cannot be read stands in with the last one it gave, so a model only its
// plan has is not dropped for one bad read — it was, for newestTTL, and
// routed to no one; with none, it is skipped. When no account could be read
// at all it is an error, as before, whatever stood in: an upstream that
// answers nobody is not a list to show as current.
//
// Answered from each account's last list (lastLists): a read of the model
// list — /v1/models, a client's files and install command, the admin's
// model screens, the agent's list_models — used to call every account's
// upstream every time, a ChatGPT list being 573 KB, and the Models page of
// an account being checked read it every 3 s. The lists are read again in
// the background (refreshFamilies, every newestTTL) and on Fresh; only an
// account with no list yet is read here.
func (s *Catalog) List(ctx context.Context) ([]byte, error) {
	s.refreshFamilies(ctx)
	return s.list(ctx, false)
}

// Fresh is List read from every upstream now: what an operator asks for by
// name, never what a page load does.
func (s *Catalog) Fresh(ctx context.Context) ([]byte, error) {
	return s.list(ctx, true)
}

// list is List, from the upstreams when upstream and from the last lists
// otherwise.
func (s *Catalog) list(ctx context.Context, upstream bool) ([]byte, error) {
	accounts, err := s.store.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}
	bodies, errs := s.readLists(ctx, accounts, upstream)
	var (
		parts   [][]byte
		lastErr error
		partial bool
		fresh   bool
		seen    remembered
	)
	for _, r := range s.relays {
		providerID := r.Wire.ID()
		var (
			lists   [][]byte
			serving []store.Account
		)
		for i, a := range accounts {
			if a.Provider != providerID || a.Disabled() {
				continue
			}
			body := bodies[i]
			if errs[i] == nil {
				fresh = true
			} else {
				lastErr, partial = errs[i], true
				if body = s.lastList(a.ID); body == nil {
					continue
				}
			}
			lists = append(lists, body)
			serving = append(serving, a)
		}
		if hasAccounts(accounts, providerID) {
			if seen.connected == nil {
				seen.connected, seen.unread = map[string]bool{}, map[string]bool{}
			}
			seen.connected[providerID] = true
			seen.unread[providerID] = len(lists) == 0
		}
		var part []byte
		switch {
		case len(lists) > 0:
			// Matched again over the union: each account's list was matched
			// on its own, and the union runs first account first.
			part = s.matchCatalog(ctx, providerID, mergeModels(lists, serving))
			seen.rememberAccounts(providerID, lists, serving)
		case providerID == s.defaultProvider():
			// No account to ask: the public catalogue, so the admin screens
			// have models to show before one is connected. Nothing can be
			// served until then, and no client is offered any of it
			// (available.go reads the accounts' own lists). Only
			// for the default provider: Anthropic's /v1/models refuses a
			// caller with no account token, and models.dev's other vendors
			// are their metered APIs, not what a subscription serves.
			if models := s.catalogModels(ctx, providerID); models != nil {
				part = catalogList(models)
			}
		}
		if part == nil {
			continue
		}
		seen.rememberProvider(providerID, part)
		parts = append(parts, part)
	}
	s.remember(seen, len(parts) > 0, partial)
	if len(parts) == 0 || (!fresh && lastErr != nil) {
		if lastErr == nil {
			lastErr = pool.ErrNoAccounts
		}
		return nil, lastErr
	}
	return joinLists(parts), nil
}

// readLists is every switched-on account's list, in the order of accounts,
// an error where one could not be read. fresh asks each upstream, all at once
// — one slow upstream used to hold up every account after it, and a
// request's deadline ran out on the later ones; otherwise an account's last
// list answers, and only one with none is asked. Each list read is kept, to
// answer later reads and to stand in for that account when a later read of
// it fails (lastList).
func (s *Catalog) readLists(ctx context.Context, accounts []store.Account, fresh bool) ([][]byte, []error) {
	bodies := make([][]byte, len(accounts))
	errs := make([]error, len(accounts))
	// read is that an upstream was asked: only then can a list have changed.
	var read bool
	var wg sync.WaitGroup
	for i, a := range accounts {
		if a.Disabled() || s.relayFor(a.Provider) == nil {
			continue
		}
		if !fresh {
			if kept := s.lastList(a.ID); kept != nil {
				bodies[i] = kept
				continue
			}
		}
		read = true
		wg.Add(1)
		go func() {
			defer wg.Done()
			bodies[i], errs[i] = s.ListFor(ctx, a.ID, "limit=1000")
		}()
	}
	wg.Wait()
	s.rolesMu.Lock()
	defer s.rolesMu.Unlock()
	kept := make(map[string][]byte, len(accounts))
	for i, a := range accounts {
		switch {
		case errs[i] == nil && bodies[i] != nil:
			kept[a.ID] = bodies[i]
		case s.lastLists[a.ID] != nil:
			kept[a.ID] = s.lastLists[a.ID]
		}
	}
	// Only the accounts there are now: a removed one's list goes with it.
	s.lastLists = kept
	if read {
		s.hub.Changed(live.Models)
	}
	return bodies, errs
}

// Announce tells h each list read from an upstream from now on.
func (s *Catalog) Announce(h *live.Hub) { s.hub = h }

// AccountList is one account's model list as List answers it: its last
// list, read from its upstream only when it has none or fresh asks.
func (s *Catalog) AccountList(ctx context.Context, accountID string, fresh bool) ([]byte, error) {
	if !fresh {
		if kept := s.lastList(accountID); kept != nil {
			return kept, nil
		}
	}
	body, err := s.ListFor(ctx, accountID, "limit=1000")
	if err != nil {
		return nil, err
	}
	s.rolesMu.Lock()
	if s.lastLists == nil {
		s.lastLists = map[string][]byte{}
	}
	s.lastLists[accountID] = body
	s.rolesMu.Unlock()
	s.hub.Changed(live.Models)
	return body, nil
}

// lastList is the last list an account gave, or nil.
func (s *Catalog) lastList(accountID string) []byte {
	s.rolesMu.Lock()
	defer s.rolesMu.Unlock()
	return s.lastLists[accountID]
}

// hasAccounts reports whether any account of a provider is switched on.
func hasAccounts(accounts []store.Account, providerID string) bool {
	for _, a := range accounts {
		if a.Provider == providerID && !a.Disabled() {
			return true
		}
	}
	return false
}

// joinLists is several providers' lists as one, in the providers' order. One
// list is returned as it stands — the same bytes — which is the gateway with
// one provider connected, and costs nothing to keep exact.
func joinLists(parts [][]byte) []byte {
	if len(parts) == 1 {
		return parts[0]
	}
	var data []json.RawMessage
	for _, p := range parts {
		var l struct {
			Data []json.RawMessage `json:"data"`
		}
		if json.Unmarshal(p, &l) == nil {
			data = append(data, l.Data...)
		}
	}
	list := map[string]any{"data": data, "has_more": false}
	ids := make([]string, 0, 2)
	for _, i := range []int{0, len(data) - 1} {
		if i < 0 || i >= len(data) {
			continue
		}
		var m struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(data[i], &m) == nil {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 2 {
		list["first_id"], list["last_id"] = ids[0], ids[1]
	}
	out, err := json.Marshal(list)
	if err != nil {
		return parts[0]
	}
	return out
}

// ListFor is the model list as one account sees it, unfiltered: the
// models its own subscription serves, which is what that account's switches
// are switches over. Subscriptions differ, so this is asked per account.
func (s *Catalog) ListFor(ctx context.Context, accountID, rawQuery string) ([]byte, error) {
	a, err := s.store.Account(ctx, accountID)
	if err != nil {
		return nil, err
	}
	r := s.relayFor(a.Provider)
	if r == nil {
		return nil, fmt.Errorf("this gateway does not serve the %s provider", a.Provider)
	}
	token, err := s.pool.AccessToken(ctx, accountID)
	if err != nil {
		return nil, err
	}
	body, err := s.listModels(ctx, r, a, token, rawQuery)
	if err != nil {
		return nil, err
	}
	// Which models is the account's to say; what they are, the catalogue's,
	// under the provider's own name there.
	return s.matchCatalog(ctx, a.Provider, body), nil
}

// maxModelList bounds an account's list. Anthropic's is a few kilobytes;
// ChatGPT's carries each model's whole instructions and was 573 KB on
// 2026-10-19.
const maxModelList = 8 << 20

// listModels asks the upstream for its models with one account's credential.
//
// Addressed, authorised and read by the provider's wire, as a relayed request
// is, so the provider's address, headers and list shape stay in its package.
func (s *Catalog) listModels(ctx context.Context, r *relay.Relay, a store.Account, token, rawQuery string) ([]byte, error) {
	base := r.BaseURL
	if base == "" {
		base = r.Wire.BaseURL()
	}
	cred := provider.Credential{Token: token, AccountID: a.AccountUUID}
	method, path, reqBody := r.Wire.ModelsRequest(rawQuery, cred)
	var in io.Reader
	if reqBody != nil {
		in = bytes.NewReader(reqBody)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, in)
	if err != nil {
		return nil, err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	r.Wire.Authorize(req, cred)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream models returned %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxModelList))
	if err != nil {
		return nil, err
	}
	return r.Wire.ModelList(body)
}

// mergeModels is the union of several accounts' model lists, each less the
// models switched off on its own account, in the order the lists came: the
// first account's models as it lists them, then any the others add.
//
// The first list is returned as it stands — the same bytes — when it is the
// only one and its account has nothing off, which is the usual case and costs
// nothing to keep exact. Otherwise the result is the first list's envelope
// with its data replaced, and the paging fields made true of what is in it.
func mergeModels(lists [][]byte, accounts []store.Account) []byte {
	if len(lists) == 1 && len(accounts[0].ModelsOff) == 0 {
		return lists[0]
	}

	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(lists[0], &envelope); err != nil {
		return lists[0]
	}
	seen := map[string]bool{}
	var (
		kept          []json.RawMessage
		first, latest string
	)
	for i, body := range lists {
		var list struct {
			Data []json.RawMessage `json:"data"`
		}
		if json.Unmarshal(body, &list) != nil {
			continue
		}
		for _, e := range list.Data {
			var m struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(e, &m) != nil || m.ID == "" {
				continue
			}
			key := store.ModelKey(m.ID)
			if seen[key] || !accounts[i].Serves(m.ID) {
				continue
			}
			seen[key] = true
			kept = append(kept, e)
			if first == "" {
				first = m.ID
			}
			latest = m.ID
		}
	}
	if kept == nil {
		kept = []json.RawMessage{}
	}
	set := func(field string, v any) {
		if raw, err := json.Marshal(v); err == nil {
			envelope[field] = raw
		}
	}
	set("data", kept)
	// Every account's list was asked for in full, so this is all of it.
	set("has_more", false)
	if first != "" {
		set("first_id", first)
		set("last_id", latest)
	}
	out, err := json.Marshal(envelope)
	if err != nil {
		return lists[0]
	}
	return out
}
