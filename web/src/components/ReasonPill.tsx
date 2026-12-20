import { denialReasonDescription, denialReasonLabel } from '../format'
import { InfoTip } from './InfoTip'

interface ReasonPillProps {
  reason?: string
  detail?: string
}

export function ReasonPill({ reason, detail }: ReasonPillProps) {
  if (!reason) {
    return null
  }

  const label = denialReasonLabel(reason)
  const tip = detail?.trim() || denialReasonDescription(reason)

  return (
    <InfoTip
      text={tip}
      label={`About ${label}`}
      trigger={<span class="pill">{label}</span>}
      triggerClass="kind-pill-btn"
    />
  )
}
