import * as React from 'react'
import { useQuery } from '@tanstack/react-query'
import { PageHeader } from '@/components/page-header'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { AppDialog as Dialog } from '@/components/app-dialog'
import { api } from '@/lib/endpoints'
import { formatTime } from '@/lib/format'
import type { AuditEntry } from '@/types/api'

export function AuditPage() {
  const audit = useQuery({ queryKey: ['audit'], queryFn: api.audit })
  const [detailID, setDetailID] = React.useState<number | null>(null)

  const columns: Column<AuditEntry>[] = [
    { key: 'time', header: '时间', cell: (a) => <span className="whitespace-nowrap text-xs">{formatTime(a.created_at)}</span> },
    { key: 'actor', header: '操作者', cell: (a) => <span className="font-mono text-xs">{a.actor}</span> },
    { key: 'action', header: '动作', cell: (a) => <code className="rounded bg-muted px-1.5 py-0.5 text-xs">{a.action}</code> },
    { key: 'target', header: '目标', cell: (a) => <span className="block max-w-md truncate font-mono text-xs">{a.target || '—'}</span> },
  ]

  return (
    <div>
      <PageHeader title="审计日志" description="管理端的写操作记录" />
      <DataTable
        columns={columns}
        rows={audit.data ?? []}
        loading={audit.isLoading}
        empty="暂无操作记录"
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
  const detail = useQuery({ queryKey: ['audit', id], queryFn: () => api.auditEntry(id) })
  const d = detail.data
  const body = d?.detail_json

  return (
    <Dialog open onClose={onClose} title={`审计 #${id}`} width={720}>
      {detail.isLoading && <div className="py-8 text-center text-sm text-muted-foreground">加载中…</div>}
      {detail.isError && <div className="py-8 text-center text-sm text-red-600">加载失败</div>}
      {d && (
        <>
          <dl className="grid grid-cols-2 gap-x-6 gap-y-2 text-sm">
            <Row label="时间" value={formatTime(d.created_at)} />
            <Row label="操作者" value={<span className="font-mono text-xs">{d.actor}</span>} />
            <Row label="动作" value={<code className="rounded bg-muted px-1.5 py-0.5 text-xs">{d.action}</code>} />
            <Row label="目标" value={<span className="font-mono text-xs">{d.target || '—'}</span>} />
          </dl>
          <div className="mt-4">
            <div className="mb-1 text-xs font-medium text-muted-foreground">详情</div>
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
