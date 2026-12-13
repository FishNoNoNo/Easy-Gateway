import * as React from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { PageHeader } from '@/components/page-header'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { RefreshButton } from '@/components/common/refresh-button'
import { AppDialog as Dialog } from '@/components/app-dialog'
import { api } from '@/lib/endpoints'
import { formatTime } from '@/lib/format'
import type { AuditEntry } from '@/types/api'

export function AuditPage() {
  const { t } = useTranslation(['audit', 'common'])
  const audit = useQuery({ queryKey: ['audit'], queryFn: api.audit })
  const [detailID, setDetailID] = React.useState<number | null>(null)

  const columns: Column<AuditEntry>[] = [
    { key: 'time', header: t('time'), cell: (a) => <span className="whitespace-nowrap text-xs">{formatTime(a.created_at)}</span> },
    { key: 'actor', header: t('actor'), cell: (a) => <span className="font-mono text-xs">{a.actor}</span> },
    { key: 'action', header: t('action'), cell: (a) => <code className="rounded bg-muted px-1.5 py-0.5 text-xs">{a.action}</code> },
    { key: 'target', header: t('target'), cell: (a) => <span className="block max-w-md truncate font-mono text-xs">{a.target || '—'}</span> },
  ]

  return (
    <div>
      <PageHeader
        title={t('title')}
        description={t('description')}
        actions={<RefreshButton pending={audit.isFetching} onClick={() => audit.refetch()} />}
      />
      <DataTable
        columns={columns}
        rows={audit.data ?? []}
        loading={audit.isLoading}
        empty={t('empty')}
        rowKey={(a) => a.id}
        onRowClick={(a) => setDetailID(a.id)}
      />
      {detailID !== null && (
        <AuditDetailDialog id={detailID} onClose={() => setDetailID(null)} />
      )}
    </div>
  )
}

// AuditDetailDialog loads one entry's detail document on demand; the list omits
// it.
function AuditDetailDialog({ id, onClose }: { id: number; onClose: () => void }) {
  const { t } = useTranslation(['audit', 'common'])
  const detail = useQuery({ queryKey: ['audit', id], queryFn: () => api.auditEntry(id) })
  const d = detail.data
  const body = d?.detail_json

  return (
    <Dialog open onClose={onClose} title={t('detailTitle', { id })} width={720}>
      {detail.isLoading && <div className="py-8 text-center text-sm text-muted-foreground">{t('common:state.loading')}</div>}
      {detail.isError && <div className="py-8 text-center text-sm text-red-600">{t('common:state.error')}</div>}
      {d && (
        <>
          <dl className="grid grid-cols-2 gap-x-6 gap-y-2 text-sm">
            <Row label={t('time')} value={formatTime(d.created_at)} />
            <Row label={t('actor')} value={<span className="font-mono text-xs">{d.actor}</span>} />
            <Row label={t('action')} value={<code className="rounded bg-muted px-1.5 py-0.5 text-xs">{d.action}</code>} />
            <Row label={t('target')} value={<span className="font-mono text-xs">{d.target || '—'}</span>} />
          </dl>
          <div className="mt-4">
            <div className="mb-1 text-xs font-medium text-muted-foreground">{t('detail')}</div>
            <pre className="max-h-72 overflow-auto rounded-md bg-muted p-3 text-[11px]">
              {body == null ? '—' : JSON.stringify(body, null, 2)}
            </pre>
          </div>
        </>
      )}
    </Dialog>
  )
}

function Row({ label, value }: { label: string; value: React.ReactNode }) {
  return (
    <div className="flex flex-col">
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd>{value}</dd>
    </div>
  )
}
