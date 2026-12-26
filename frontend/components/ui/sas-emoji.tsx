import type { SasSymbol } from '@/lib/sas'

interface SasEmojiProps {
  symbols: SasSymbol[]
  /** Who the code is shared with, for the caption. */
  peerLabel?: string
  compact?: boolean
}

/**
 * Emoji both devices must show identically. Different emoji mean someone in
 * between swapped the keys (a rewritten code or a compromised server).
 */
export function SasEmoji({ symbols, peerLabel = 'the other device', compact = false }: SasEmojiProps) {
  const spoken = symbols.map((symbol) => symbol.name).join(', ')
  return (
    <div className="flex flex-col gap-1.5">
      <ol
        aria-label={`Security emoji: ${spoken}`}
        className={compact ? 'flex flex-wrap gap-1' : 'grid grid-cols-7 gap-1 rounded-2xl bg-muted/60 p-2'}
      >
        {symbols.map((symbol, index) => (
          <li key={index} className="flex flex-col items-center gap-0.5" title={symbol.name}>
            <span aria-hidden className={compact ? 'text-lg leading-none' : 'text-2xl leading-none'}>{symbol.emoji}</span>
            {compact ? null : <span aria-hidden className="text-[10px] leading-tight text-muted-foreground">{symbol.name}</span>}
          </li>
        ))}
      </ol>
      <p className="text-xs text-muted-foreground">
        Check that {peerLabel} shows the same emoji. If they differ, stop: someone may be intercepting the connection.
      </p>
    </div>
  )
}
