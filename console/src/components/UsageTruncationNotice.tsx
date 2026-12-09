import type { UsageCompleteness } from '../api/usage'
import { Notice } from './ui'

export interface UsageTruncationNoticeProps {
  truncated?: boolean
  recordsScanned?: number | string | null
  completeness?: UsageCompleteness | string
  excludedCorrelatedReported?: number | string | null
  notes?: readonly string[]
  subject?: string
}

export function UsageTruncationNotice({
  truncated,
  recordsScanned,
  completeness,
  excludedCorrelatedReported,
  notes,
  subject = 'Usage',
}: UsageTruncationNoticeProps) {
  const completenessObj =
    completeness && typeof completeness === 'object' ? completeness : undefined
  const completenessText =
    typeof completeness === 'string'
      ? completeness
      : completenessObj?.complete === false
        ? 'incomplete'
        : undefined
  const writeFailures = completenessObj?.known_write_failures ?? 0
  const scanTruncated = Boolean(truncated) || completenessText === 'truncated'
  const partialCompleteness =
    Boolean(completenessText && completenessText !== 'complete' && !scanTruncated) || writeFailures > 0
  const cleanNotes = (notes ?? []).map((n) => n.trim()).filter(Boolean)

  let scannedLabel: string | undefined
  if (typeof recordsScanned === 'number' && Number.isFinite(recordsScanned) && recordsScanned > 0) {
    scannedLabel = recordsScanned.toLocaleString()
  } else if (typeof recordsScanned === 'string' && /^\d+$/.test(recordsScanned) && recordsScanned !== '0') {
    scannedLabel = BigInt(recordsScanned).toLocaleString()
  }

  let excludedCount = 0n
  if (typeof excludedCorrelatedReported === 'number' && Number.isFinite(excludedCorrelatedReported) && excludedCorrelatedReported > 0) {
    excludedCount = BigInt(Math.trunc(excludedCorrelatedReported))
  } else if (typeof excludedCorrelatedReported === 'string' && /^\d+$/.test(excludedCorrelatedReported)) {
    excludedCount = BigInt(excludedCorrelatedReported)
  }

  if (!scanTruncated && !partialCompleteness && excludedCount === 0n && cleanNotes.length === 0) {
    return null
  }

  return (
    <Notice tone={scanTruncated || partialCompleteness ? 'warning' : 'unknown'} role="alert">
      {scanTruncated && (
        <p>
          {scannedLabel
            ? `${subject} is truncated. Truncated: totals cover only the newest ${scannedLabel} records (lower bound).`
            : `${subject} is truncated. Truncated: totals cover only a subset of records (lower bound).`}
        </p>
      )}
      {!scanTruncated && partialCompleteness && (
        <p>
          {writeFailures > 0
            ? `${subject} may be incomplete (${writeFailures.toLocaleString()} write failure(s) recorded); missing records are not treated as zero.`
            : `${subject} is incomplete (${completenessText}); missing counters are not treated as zero.`}
        </p>
      )}
      {excludedCount > 0n && (
        <p>
          {excludedCount === 1n
            ? '1 reported record has been left out because it was already matched to managed usage.'
            : `${excludedCount.toLocaleString()} reported records have been left out because they were already matched to managed usage.`}
        </p>
      )}
      {cleanNotes.map((note, idx) => (
        <p key={idx}>{note}</p>
      ))}
    </Notice>
  )
}
