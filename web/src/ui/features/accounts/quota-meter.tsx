import { useState } from 'react'
import { api, type Quota } from '../../../api/client'
import { FIVE_HOURS_S, QuotaWindow, SEVEN_DAYS_S, windowShort, windowTitle } from '../../domain/quota'
import { Button, HoverTip, InlineMeter, MeterRow, Muted, Stack, UsageBar } from '../../primitives'
import { relative } from '../../format'
import { providerOf } from '../../providers'

/**
 * The two headline windows, short enough for a row: the account list, and the
 * header of an account's page.
 *
 * Drawn from the same QuotaWindow as the full meter below, so a row and the
 * page it opens cannot colour one account differently — they used to, with
 * thresholds of their own, and the row ignored the server's severity.
 *
 * Labelled from the windows' length, which is what put each provider's
 * figures in them: ChatGPT calls its windows primary and secondary, and
 * which is which is a matter of length, not of name.
 *
 * Every account's gauges sit in one HoverTip, whose bubble is the account's
 * rows (usageRows) with their shares and resets: the same rows the account's
 * page draws, so the two cannot disagree, and the same widget for every
 * provider. No gauge carries a browser tooltip of its own.
 *
 * An account with neither window but rows of its own — Google's, an
 * allowance per line of models — has no one figure for the whole account:
 * its allowances are spent apart, and an average of them would describe
 * none. So its gauge is the fullest allowance, the one that refuses first,
 * as an account's binding window is, labelled by its length as every gauge
 * is ("7d"). One gauge, because the label's slot holds a length and not a
 * line's name; the bubble names them all.
 */
export function QuotaGauges({ quota, stacked = false }: { quota: Quota; stacked?: boolean }) {
  const money = balances(quota)
  if (money.length > 0) {
    // Money left has no share to draw: the figure, red once it will not serve.
    return (
      <span className={stacked ? 'inline-flex flex-col gap-1' : 'inline-flex items-center gap-3'}>
        {money.map((b) => (
          <span key={b.amount} className={`text-xs tabular-nums ${b.critical ? 'font-medium text-error' : 'text-on-surface'}`}>
            {b.amount}
          </span>
        ))}
      </span>
    )
  }
  return (
    <HoverTip label="Subscription usage" tip={<UsageTip rows={usageRows(quota)} />}>
      {/* The row the list and the page header lay gauges in, or the column
          the activity table stacks them in. */}
      <span className={stacked ? 'inline-flex flex-col gap-1' : 'inline-flex items-center gap-3'}>
        {headline(quota).map((h) => (
          <Gauge key={h.seconds} label={windowShort(h.seconds)} window={h.window} />
        ))}
      </span>
    </HoverTip>
  )
}

/** A headline window: its length, and how much of it is spent. */
type Headline = { seconds: number; window: QuotaWindow }

/**
 * What an account's headline says: the two windows, or the fullest
 * allowance for an account with neither (see QuotaGauges). The gauges and
 * the account page's figures both read it, so neither prints a window the
 * account does not have — the page used to print Google's absent windows as
 * "-1%".
 */
export function headline(quota: Quota): Headline[] {
  // A balance has no window to head with (balances).
  if (balances(quota).length > 0) return []
  const windowed = quota.five_hour_util >= 0 || quota.seven_day_util >= 0
  const limits = quota.limits ?? []
  if (!windowed && limits.length > 0) {
    const fullest = limits.reduce((a, b) => (b.percent > a.percent ? b : a))
    return [{ seconds: fullest.window_seconds ?? 0, window: new QuotaWindow(fullest.percent, fullest.severity) }]
  }
  const both = [
    { seconds: FIVE_HOURS_S, util: quota.five_hour_util, window: new QuotaWindow(quota.five_hour_util, quota.five_hour_status) },
    { seconds: SEVEN_DAYS_S, util: quota.seven_day_util, window: new QuotaWindow(quota.seven_day_util, quota.seven_day_status) },
  ]
  // Once read, only the windows the account has: a subscription without a
  // session limit has no 5-hour window, and an empty gauge for it read as
  // one unused. Never read, both, each saying so.
  return (windowed ? both.filter((h) => h.util >= 0) : both).map(({ seconds, window }) => ({ seconds, window }))
}

function Gauge({ label, window: w }: { label: string; window: QuotaWindow }) {
  return (
    <InlineMeter
      label={label}
      percent={w.percent}
      tone={w.tone}
      figure={w.percent === null ? '–' : w.label}
      alert={w.level === 'critical'}
    />
  )
}

/** A balance: money left, in one currency, and whether it will not serve. */
type Balance = { amount: string; critical: boolean }

/**
 * An account's balances, when it is paid by the token rather than by a
 * subscription (DeepSeek's): rows carrying an amount instead of a share,
 * which no gauge can draw. Empty for every other account.
 */
export function balances(quota: Quota): Balance[] {
  return (quota.limits ?? [])
    .filter((l) => (l.amount ?? '') !== '')
    .map((l) => ({ amount: l.amount ?? '', critical: l.severity === 'critical' || !quota.allowed }))
}

/** One row of an account's usage, as the page and the bubble both say it. */
type UsageRow = {
  title: string
  window: QuotaWindow
  resets?: string
  active: boolean
}

/**
 * An account's usage as rows: the server's own normalised rows when it sent
 * them — Claude's /usage rows, ChatGPT's windows, Google's allowances —
 * otherwise the two headline windows, which it always sends. The one source
 * of what an account's usage says, for the full meter and the gauges' bubble.
 */
function usageRows(quota: Quota): UsageRow[] {
  if (quota.limits !== undefined && quota.limits.length > 0) {
    return quota.limits.map((l) => ({
      title: l.title !== '' ? l.title : windowTitle(l.window_seconds ?? 0),
      window: new QuotaWindow(l.percent, l.severity),
      resets: l.resets_at,
      active: l.is_active,
    }))
  }
  const rows = [
    {
      title: windowTitle(FIVE_HOURS_S),
      window: new QuotaWindow(quota.five_hour_util, quota.five_hour_status),
      resets: quota.five_hour_reset,
      active: false,
      util: quota.five_hour_util,
    },
    {
      title: windowTitle(SEVEN_DAYS_S),
      window: new QuotaWindow(quota.seven_day_util, quota.seven_day_status),
      resets: quota.seven_day_reset,
      active: false,
      util: quota.seven_day_util,
    },
  ]
  // As the gauges: once either window is read, only the ones the account has.
  const windowed = rows.some((r) => r.util >= 0)
  return (windowed ? rows.filter((r) => r.util >= 0) : rows).map(({ util: _util, ...r }) => r)
}

/** What a row says after its title, the page's hint and the bubble alike. */
function rowHint(r: UsageRow): string {
  const known = r.window.percent !== null
  return [r.window.flag, known && r.resets !== undefined && r.resets !== '' ? `resets ${relative(r.resets)}` : '']
    .filter((s) => s !== '')
    .join(' · ')
}

/**
 * The gauges' bubble: each row a point, its name on one line and its figures
 * on the next. Two lines rather than one sentence, so a long name — "Gemini —
 * 15 models" — wraps by itself and never carries half a figure with it: one
 * line read "resets in" and the next "7d". The figures do not break inside.
 */
function UsageTip({ rows }: { rows: UsageRow[] }) {
  return (
    <>
      {rows.map((r) => {
        const figures = [r.window.percent === null ? 'not read yet' : `${r.window.label} used`, rowHint(r)]
          .filter((s) => s !== '')
          .join(' · ')
        return (
          <p key={r.title}>
            <span className="block font-medium">{r.title}</span>
            <span className="block whitespace-nowrap text-on-surface-variant">{figures}</span>
          </p>
        )
      })}
    </>
  )
}

/**
 * Asking the provider for an account's windows now rather than at the next
 * poll, and the button that does it: on the account's overview and on its
 * Usage page, which both show the windows. `reading` is for QuotaMeter's
 * pending line.
 */
export function useQuotaRead(accountId: string, onDone: () => void) {
  const [reading, setReading] = useState(false)
  const read = () => {
    setReading(true)
    void api.accounts
      .refreshUsage(accountId)
      .catch(() => {})
      .finally(() => {
        setReading(false)
        onDone()
      })
  }
  return { reading, read }
}

export function ReadAgain({ reading, onRead }: { reading: boolean; onRead: () => void }) {
  return (
    <Button variant="outlined" size="sm" icon="refresh" busy={reading} onClick={onRead}>
      {reading ? 'Reading…' : 'Read again'}
    </Button>
  )
}

/**
 * What the subscription has left — for Claude the same rows `/usage` prints in
 * the client, because they come from the same place, /api/oauth/usage; for
 * ChatGPT one row per window, as the backend reports them, titled by length.
 *
 * These are the subscription's own figures, so they count every client on the
 * account rather than only traffic through this gateway. Percentages arrive
 * 0-100, as the endpoints send them.
 */
export default function QuotaMeter({
  quota,
  pending,
  provider,
}: {
  quota: Quota | undefined
  pending: boolean
  /** Whose figures, for saying where they come from. */
  provider: string
}) {
  const from = providerOf(provider)?.usage
  if (quota === undefined) {
    return (
      <Muted size="xs">
        {pending ? 'Reading the subscription usage…' : 'Subscription usage is not available yet.'}
      </Muted>
    )
  }

  const money = balances(quota)
  if (money.length > 0) {
    return (
      <Stack gap={3}>
        {money.map((b) => (
          <MeterRow
            key={b.amount}
            title={b.critical ? 'Will not serve until topped up' : 'Left to spend'}
            figure={b.amount}
            alert={b.critical}
            active
          >
            {null}
          </MeterRow>
        ))}
        <Muted size="xs">
          Read {relative(quota.updated_at)}; the same figure as {from?.client ?? 'its own pages'}.
        </Muted>
      </Stack>
    )
  }

  const rows = usageRows(quota)

  return (
    <Stack gap={3}>
      {rows.map((r) => (
        <Window key={r.title} {...r} />
      ))}
      <Muted size="xs">
        From the account&rsquo;s own usage endpoint
        {from !== undefined && <> at {from.source}</>}, read {relative(quota.updated_at)} — the same
        figures as {from !== undefined ? from.client : 'its own client shows'}, so they include
        whatever else uses this account.
      </Muted>
    </Stack>
  )
}

function Window(r: UsageRow) {
  const { title, window: w, active } = r
  // A window never read has no reset to speak of, and is not the one binding.
  const known = w.percent !== null
  return (
    <MeterRow
      title={
        <>
          {title}
          {/* The server marks the window currently doing the limiting. */}
          {known && active && <span className="ml-1.5 text-on-surface-variant">· binding</span>}
        </>
      }
      figure={w.label}
      // The flag and the reset together: a window flagged as close to its
      // limit is exactly the one whose reset you want to know, and the flag
      // used to take the reset's place.
      hint={rowHint(r) || undefined}
      alert={w.level === 'critical'}
      active={known && active}
    >
      <UsageBar percent={w.percent} tone={w.tone} />
    </MeterRow>
  )
}
