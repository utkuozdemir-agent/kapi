import { InfoTip } from './InfoTip'

interface KindMeta {
  tone: string
  description: string
  href: string
}

const KIND_META: Record<string, KindMeta> = {
  chat: {
    tone: '',
    description:
      'Generates text, answers questions, writes code, and reasons over text or images in a conversation.',
    href: 'https://en.wikipedia.org/wiki/Large_language_model',
  },
  embedding: {
    tone: 'info',
    description:
      'Converts text into numeric vectors so search systems can find items by meaning rather than exact keywords.',
    href: 'https://en.wikipedia.org/wiki/Word_embedding',
  },
  rerank: {
    tone: 'info',
    description:
      'Scores and reorders search results by how closely each document answers a query to improve retrieval accuracy.',
    href: 'https://en.wikipedia.org/wiki/Learning_to_rank',
  },
  audio: {
    tone: 'purple',
    description:
      'Processes speech, either transcribing spoken audio into text (speech-to-text) or speaking written text aloud (text-to-speech).',
    href: 'https://en.wikipedia.org/wiki/Speech_recognition',
  },
  image: {
    tone: 'warn',
    description: 'Generates new images from text prompts or edits existing images.',
    href: 'https://en.wikipedia.org/wiki/Text-to-image_model',
  },
  decision: {
    tone: 'ok',
    description:
      'Evaluates structured choices, policies, or classifications and returns a direct decision instead of free-form prose.',
    href: 'https://en.wikipedia.org/wiki/Decision_support_system',
  },
}

interface KindPillProps {
  kind?: string
}

export function KindPill({ kind = 'chat' }: KindPillProps) {
  const key = kind || 'chat'
  const meta = KIND_META[key]
  if (!meta) {
    return <span class="pill">{key}</span>
  }

  return (
    <InfoTip
      text={meta.description}
      link={{ label: 'Learn more', href: meta.href }}
      trigger={<span class={`pill ${meta.tone}`}>{key}</span>}
      triggerClass="kind-pill-btn"
      label={`About ${key} models`}
    />
  )
}
