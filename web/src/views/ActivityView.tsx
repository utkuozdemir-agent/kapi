import type { Status } from '../api'

interface ActivityViewProps {
  status: Status
  search: string
  nowMs: number
  onNavigate: (to: string, replace?: boolean) => void
}

export function ActivityView(_props: ActivityViewProps) {
  return (
    <section class="panel">
      <div class="empty-state">Activity explorer loading.</div>
    </section>
  )
}
