import * as React from 'react'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Skeleton } from '@/components/ui/skeleton'
import { Pagination } from './pagination'
import { cn } from '@/lib/utils'

export interface Column<T> {
  key: string
  header: React.ReactNode
  cell: (row: T) => React.ReactNode
  className?: string
  align?: 'left' | 'right'
  width?: string
}

// isInteractive reports whether a click landed on a control rather than plain
// cell content; the row action must not fire for those.
function isInteractive(target: EventTarget | null): boolean {
  let el = target as HTMLElement | null
  while (el) {
    const tag = el.tagName
    if (tag === 'BUTTON' || tag === 'A' || tag === 'INPUT' || tag === 'SELECT' ||
        tag === 'TEXTAREA' || tag === 'LABEL' || el.getAttribute('role') === 'switch') {
      return true
    }
    el = el.parentElement
  }
  return false
}

export function DataTable<T>({
  columns, rows, loading, empty, page, pageSize, total, onPage, onPageSize,
  onRowClick, rowKey, className,
}: {
  columns: Column<T>[]
  rows: T[]
  loading?: boolean
  empty: string
  page?: number
  pageSize?: number
  total?: number
  onPage?: (p: number) => void
  onPageSize?: (n: number) => void
  onRowClick?: (row: T) => void
  rowKey: (row: T) => string | number
  className?: string
}) {
  const paginated = page !== undefined && total !== undefined && onPage && onPageSize

  return (
    <div className={cn('overflow-hidden rounded-lg border bg-card', className)}>
      {loading ? (
        <div className="space-y-2 p-4">
          {Array.from({ length: 6 }).map((_, i) => (
            <Skeleton key={i} className="h-9 w-full" />
          ))}
        </div>
      ) : rows.length === 0 ? (
        <div className="py-16 text-center text-sm text-muted-foreground">{empty}</div>
      ) : (
        <Table>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              {columns.map((c) => (
                <TableHead
                  key={c.key}
                  style={{ width: c.width }}
                  className={cn(c.align === 'right' && 'text-right', c.className)}
                >
                  {c.header}
                </TableHead>
              ))}
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((row) => (
              <TableRow
                key={rowKey(row)}
                onClick={
                  onRowClick
                    ? (e) => {
                        if (!isInteractive(e.target)) onRowClick(row)
                      }
                    : undefined
                }
                className={cn(onRowClick && 'cursor-pointer')}
              >
                {columns.map((c) => (
                  <TableCell key={c.key} className={cn(c.align === 'right' && 'text-right', c.className)}>
                    {c.cell(row)}
                  </TableCell>
                ))}
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      {paginated && (
        <Pagination page={page} pageSize={pageSize!} total={total!} onPage={onPage!} onPageSize={onPageSize!} />
      )}
    </div>
  )
}
