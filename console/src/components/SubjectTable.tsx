import type { ReactNode } from 'react'
import ShortId from './ShortId'
import { EmptyState, Table, Td, Th } from './ui'

export type SubjectKind = 'agent' | 'user' | 'client' | 'group' | 'principal' | 'registration'

export interface SubjectRow {
  kind: SubjectKind
  id: string
  /** Human label; falls back to id. */
  label?: string
  /** Free-form secondary text (identity source, how it authenticates, ...). */
  detail?: ReactNode
}

const KIND_LABEL: Record<SubjectKind, string> = {
  agent: 'Agent', user: 'User', client: 'Client', group: 'Group', principal: 'Principal', registration: 'Client registration',
}

/**
 * Table of callers. The subject is its label, or its ID shortened with the full
 * value in the tooltip, with its kind on a muted second line. Used for an access
 * point's subject constraints and for the Overview lists, which add columns.
 */
export default function SubjectTable({ rows, caption, empty, columns, actions, detailHeader = 'Detail', hideKind = false }: {
  rows: SubjectRow[]
  caption: string
  empty: ReactNode
  columns?: { header: string; numeric?: boolean; cell: (row: SubjectRow) => ReactNode }[]
  actions?: (row: SubjectRow) => ReactNode
  detailHeader?: string
  /** Leave out the kind line when every row has the same kind (a single-kind tab). */
  hideKind?: boolean
}) {
  if (rows.length === 0) return <EmptyState>{empty}</EmptyState>
  return (
    <Table caption={caption}>
      <thead>
        <tr>
          <Th>Subject</Th>
          <Th>{detailHeader}</Th>
          {columns?.map(c => <Th key={c.header} align={c.numeric ? 'right' : undefined}>{c.header}</Th>)}
          {actions && <Th><span className="sr-only">Actions</span></Th>}
        </tr>
      </thead>
      <tbody>
        {rows.map(row => {
          const labelled = !!row.label && row.label !== row.id
          return (
            <tr key={`${row.kind}:${row.id}`}>
              <Td>
                <div className="font-medium">{labelled ? <span title={row.id}>{row.label}</span> : <ShortId value={row.id} />}</div>
                {(!hideKind || labelled) && <div className="text-xs text-muted">{!hideKind && KIND_LABEL[row.kind]}{labelled && <>{!hideKind && ' · '}<span className="whitespace-nowrap"><ShortId value={row.id} /></span></>}</div>}
              </Td>
              <Td className="min-w-48">{row.detail ?? '—'}</Td>
              {columns?.map(c => <Td key={c.header} numeric={c.numeric}>{c.cell(row)}</Td>)}
              {actions && <Td className="whitespace-nowrap">{actions(row)}</Td>}
            </tr>
          )
        })}
      </tbody>
    </Table>
  )
}
