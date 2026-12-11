/**
 * A list of models as a tree: provider › family › model, newest first at each
 * level. What every model checklist is drawn from — an account's
 * Models page, a client's Allowed models — so they group alike. Pure: no
 * React, so `make test-web` exercises it.
 *
 * The families:
 *
 *   - Claude by line — Opus, Sonnet, Haiku, Fable — from the model's `line`
 *     when the list carries one, else from its id (claude-opus-5-5 is opus),
 *     the rule the gateway's own claude:<family> targets follow
 *     (internal/service/models, familyOf).
 *   - ChatGPT by generation, from the slug's version: gpt-6.1-sol is GPT-6.1;
 *     gpt-6-astra, gpt-6-sol and gpt-6-luna are GPT-6; gpt-5.6-sol, -terra and
 *     -luna GPT-5.6 (the backend's list, 2026-10-19). Not by the suffix
 *     (sol, luna, terra): a suffix spans generations — there is a gpt-6-sol
 *     and a gpt-5.6-sol — so grouping by it would put the newest model beside
 *     one two releases old, and fold nothing that is out of date. A
 *     generation is what goes out of date as a whole, which is what folding
 *     the older families away is for, and it is what openai:light reads as
 *     "that one's generation".
 *   - Gemini by family — Pro, Flash, Flash Lite, Argon — as the list gives
 *     it (`family`, read off what Google says the model is), else from the
 *     id (gemini-3-pro-preview is pro), the rule the gateway's own
 *     gemini:<family> targets follow; a variant past the family
 *     (…-preview-customtools) is Other, as the gateway offers it as itself.
 *
 * Newest first: a family by its newest model, a model by its release date.
 * The ChatGPT backend lists no dates, so there a generation is ordered by its
 * version and a model within it by the backend's own ranking (priority).
 */

import { providerTitle } from '../clients/specs'

/** What the tree reads off a model: the fields both providers' lists have. */
export interface TreeModel {
  id: string
  display_name?: string
  created_at?: string
  line?: string
  provider?: string
  priority?: number
  /**
   * The family word the provider's list gave the model — Google's, read off
   * what the upstream says the model is ("" for none) — over its id's.
   */
  family?: string
  /**
   * The family an entry stands for, when it is a family offered as one
   * (internal/service/models, Offered): drawn as a row of its own under its
   * provider, since a family of one row folded under its own name is a
   * level for nothing.
   */
  follows?: string
}

export interface ModelFamily<T> {
  /** provider/family: unique in the tree, and what a fold is remembered by. */
  key: string
  title: string
  /** Newest first. */
  models: T[]
}

export interface ModelProvider<T> {
  key: string
  title: string
  /** Newest first. */
  families: ModelFamily<T>[]
}

const OTHER = 'other'

/** The family key the families offered as one are kept under, and drawn flat. */
const OFFERED = ':families'

/** The numbers in a version, for comparing: "6.1" is [6, 1]. */
function version(s: string): number[] {
  return s.split(/[.-]/).filter((p) => /^\d+$/.test(p)).map(Number)
}

/** Positive when a is the later version. A longer one wins a tie: 6.1 after 6. */
function compareVersions(a: number[], b: number[]): number {
  for (let i = 0; i < Math.max(a.length, b.length); i++) {
    const d = (a[i] ?? -1) - (b[i] ?? -1)
    if (d !== 0) return d
  }
  return 0
}

/** A model's family: its key within the provider, and how it is named. */
export function familyOf(m: TreeModel): { key: string; title: string } {
  const provider = m.provider ?? 'anthropic'
  const id = m.id.toLowerCase()
  if (provider === 'openai') {
    const v = /^gpt-(\d+(?:\.\d+)*)/.exec(id)?.[1]
    return v !== undefined ? { key: `gpt-${v}`, title: `GPT-${v}` } : { key: OTHER, title: 'Other' }
  }
  if (provider === 'deepseek') {
    // No families: deepseek-flash is itself the name DeepSeek moves on.
    return { key: 'deepseek', title: 'DeepSeek' }
  }
  if (provider === 'google') {
    // The list's family when it gave one, else the word after the version,
    // as internal/service/models reads them: pro, flash, flash-lite, or a
    // name such as argon.
    const tier =
      m.family !== undefined
        ? m.family || undefined
        : /^gemini-\d+(?:\.\d+)*-([a-z]+(?:-lite)?)(?:-preview)?$/.exec(id)?.[1]
    if (tier === undefined) return { key: OTHER, title: 'Other' }
    const title = tier
      .split('-')
      .map((w) => w.charAt(0).toUpperCase() + w.slice(1))
      .join(' ')
    return { key: tier, title }
  }
  // A line may be a word or a phrase ("Claude Opus"); its last word is the
  // family either way.
  const line = (m.line ?? '').trim().toLowerCase().split(/\s+/).pop() ?? ''
  const fam = line !== '' ? line : (/^claude-([a-z]+)-/.exec(id)?.[1] ?? '')
  return fam !== '' ? { key: fam, title: fam.charAt(0).toUpperCase() + fam.slice(1) } : { key: OTHER, title: 'Other' }
}

/** Positive when a is the newer model. */
function compareModels(a: TreeModel, b: TreeModel): number {
  const ad = a.created_at ?? ''
  const bd = b.created_at ?? ''
  if (ad !== bd && ad !== '' && bd !== '') return ad < bd ? -1 : 1
  // The backend's ranking, best first, where neither is dated.
  if (a.priority !== undefined || b.priority !== undefined) {
    return (b.priority ?? Infinity) - (a.priority ?? Infinity)
  }
  return compareVersions(version(a.id), version(b.id))
}

/** Positive when family a is the newer, by its newest model; Other last. */
function compareFamilies<T extends TreeModel>(a: ModelFamily<T>, b: ModelFamily<T>): number {
  const ao = a.key.endsWith(`/${OTHER}`)
  const bo = b.key.endsWith(`/${OTHER}`)
  if (ao !== bo) return ao ? -1 : 1
  const an = a.models[0]
  const bn = b.models[0]
  if (an === undefined || bn === undefined) return 0
  const ad = an.created_at ?? ''
  const bd = bn.created_at ?? ''
  if (ad !== bd && ad !== '' && bd !== '') return ad < bd ? -1 : 1
  return compareVersions(version(a.title), version(b.title))
}

const PROVIDER_ORDER = ['anthropic', 'openai', 'google', 'deepseek']

/** The models as a tree, each level newest first; providers Claude, then ChatGPT, then Gemini, then any other. */
export function modelTree<T extends TreeModel>(models: readonly T[]): ModelProvider<T>[] {
  const byProvider = new Map<string, Map<string, ModelFamily<T>>>()
  for (const m of models) {
    const p = m.provider ?? 'anthropic'
    const f = (m.follows ?? '') !== '' ? { key: OFFERED, title: '' } : familyOf(m)
    const families = byProvider.get(p) ?? new Map<string, ModelFamily<T>>()
    byProvider.set(p, families)
    const key = `${p}/${f.key}`
    const family = families.get(key) ?? { key, title: f.title, models: [] }
    families.set(key, family)
    family.models.push(m)
  }
  const rank = (p: string) => {
    const i = PROVIDER_ORDER.indexOf(p)
    return i < 0 ? PROVIDER_ORDER.length : i
  }
  return [...byProvider.entries()]
    .sort(([a], [b]) => rank(a) - rank(b) || a.localeCompare(b))
    .map(([key, families]) => ({
      key,
      title: providerTitle(key),
      // The families offered as one keep the server's order, which is
      // newest release first already, and come before any model of no
      // family beside them.
      families: [...families.values()]
        .map((f) => (f.key.endsWith(`/${OFFERED}`) ? f : { ...f, models: [...f.models].sort((a, b) => compareModels(b, a)) }))
        .sort((a, b) => {
          const ao = a.key.endsWith(`/${OFFERED}`)
          const bo = b.key.endsWith(`/${OFFERED}`)
          return ao !== bo ? (ao ? -1 : 1) : compareFamilies(b, a)
        }),
    }))
}

/**
 * The newest model of each family on and every other one off: what a client
 * usually wants once a release supersedes the last, and the one-click way
 * back to a short list after a few generations have piled up. "Newest" is
 * the tree's own order — the model a family lists first, the one the
 * gateway's claude:<family> targets follow.
 */
export function newestOnly<T extends TreeModel>(tree: readonly ModelProvider<T>[]): Map<string, boolean> {
  const want = new Map<string, boolean>()
  for (const p of tree) {
    for (const f of p.families) {
      // A family offered as one is each its own newest: left as it is.
      if (f.key.endsWith(`/${OFFERED}`)) continue
      f.models.forEach((m, i) => want.set(m.id, i === 0))
    }
  }
  return want
}

/**
 * The writes that take a list from what is on to what is wanted: one per
 * model that differs, in the list's order, and none for a model already
 * where it should be. The API takes one model per call, so a preset costs
 * as many calls as it changes and no more.
 */
export function changes<T extends { id: string }>(
  models: readonly T[],
  on: (m: T) => boolean,
  want: (m: T) => boolean | undefined,
): { model: T; enabled: boolean }[] {
  const out: { model: T; enabled: boolean }[] = []
  for (const m of models) {
    const w = want(m)
    if (w !== undefined && w !== on(m)) out.push({ model: m, enabled: w })
  }
  return out
}

/** A provider or a family, as a node of the checklist tree. */
export interface ModelGroup<C> {
  key: string
  label: string
  defaultOpen: boolean
  children: C[]
}

/**
 * The tree as the checklist's nodes: provider and family groups, and a leaf
 * per model built by `leaf`, which is where what a row shows is decided.
 * Open before anyone has folded one: every provider, and in each the newest
 * family alone — the one a model is likely being looked for in; the older
 * ones are a click away rather than a scroll past.
 */
export function modelNodes<T, L>(tree: readonly ModelProvider<T>[], leaf: (m: T) => L): ModelGroup<ModelGroup<L> | L>[] {
  return tree.map((p) => ({
    key: p.key,
    label: p.title,
    defaultOpen: true,
    // Families offered as one are rows of their own, straight under the
    // provider.
    children: p.families.flatMap((f, i): (ModelGroup<L> | L)[] =>
      f.key.endsWith(`/${OFFERED}`)
        ? f.models.map(leaf)
        : [{ key: f.key, label: f.title, defaultOpen: i === 0, children: f.models.map(leaf) }],
    ),
  }))
}
