import type { ReactNode } from 'react'

// design.md 18: simple line icons, 1.75px stroke on a 24px grid, rounded joins, monochrome
// (currentColor), for recognition and never decoration. Each one is React elements, so nothing is
// fetched, no sprite is referenced and no markup string is ever parsed. They are always hidden from
// assistive technology: the word beside them is the accessible name.
function Svg({ size = 16, children }: { size?: number; children: ReactNode }) {
  return (
    <svg
      className="icon"
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={1.75}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
    >
      {children}
    </svg>
  )
}

interface IconProps {
  size?: number
}

export const FolderIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <path d="M3 7.5A1.5 1.5 0 0 1 4.5 6H9l2 2h8.5A1.5 1.5 0 0 1 21 9.5v8a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 17.5z" />
  </Svg>
)

// The repository button's mark, drawn as a line icon like the rest of the set.
export const GitHubIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <path d="M15 22v-4a4.8 4.8 0 0 0-1-3.5c3 0 6-2 6-5.5.08-1.25-.27-2.48-1-3.5.28-1.15.28-2.35 0-3.5 0 0-1 0-3 1.5-2.64-.5-5.36-.5-8 0C6 2 5 2 5 2c-.3 1.15-.3 2.35 0 3.5A5.403 5.403 0 0 0 4 9c0 3.5 3 5.5 6 5.5-.39.49-.68 1.05-.85 1.65-.17.6-.22 1.23-.15 1.85v4" />
    <path d="M9 18c-4.51 2-5-2-7-2" />
  </Svg>
)

export const SignOutIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4M16 17l5-5-5-5M21 12H9" />
  </Svg>
)

export const CloseIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <path d="M6 6l12 12M18 6 6 18" />
  </Svg>
)

export const PlusIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <path d="M12 5v14M5 12h14" />
  </Svg>
)

export const BackIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <path d="M19 12H5M11 6l-6 6 6 6" />
  </Svg>
)

export const PencilIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <path d="M15.5 5.5l3 3M4 20l1-4L16.5 4.5a2.1 2.1 0 0 1 3 3L8 19z" />
  </Svg>
)

export const TrashIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <path d="M4 7h16M9 7V4.5h6V7M6.5 7l1 12.5h9l1-12.5" />
  </Svg>
)

// An open circle with its arrowhead: read it again.
export const RefreshIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <path d="M19.5 12a7.5 7.5 0 1 1-2.2-5.3M19.5 4.5v4h-4" />
  </Svg>
)

// An arrow pointing up and away: send the message.
export const SendIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <path d="M12 19V5M6 11l6-6 6 6" />
  </Svg>
)

// A stop square: end what the agent is doing.
export const StopIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <rect x="6" y="6" width="12" height="12" rx="1.5" />
  </Svg>
)

// A branch: two commits on a line and one that left it.
export const GitIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <circle cx="6" cy="5.5" r="2" />
    <circle cx="6" cy="18.5" r="2" />
    <circle cx="18" cy="8" r="2" />
    <path d="M6 7.5v9M18 10c0 4-6 3.5-11.2 7" />
  </Svg>
)

// Four unequal regions: the bento the home screen is.
export const ProjectsIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <rect x="3.5" y="3.5" width="10" height="10" rx="1" />
    <rect x="16" y="3.5" width="4.5" height="10" rx="1" />
    <rect x="3.5" y="16" width="17" height="4.5" rx="1" />
  </Svg>
)

export const InboxIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <path d="M3.5 13.5l2.5-8h12l2.5 8v5a1 1 0 0 1-1 1h-15a1 1 0 0 1-1-1z" />
    <path d="M3.5 13.5H8l1.5 2.5h5l1.5-2.5h4.5" />
  </Svg>
)

// Three sliders rather than a cog: quieter, and it reads as "adjust", which is what Settings is.
export const SettingsIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <path d="M4 7h9M17 7h3M4 17h3M11 17h9" />
    <circle cx="15" cy="7" r="2" />
    <circle cx="9" cy="17" r="2" />
  </Svg>
)

// Provider symbols are neutral, never a brand logo: a spark for Claude, a prompt for OpenCode, a
// plain box for anything else.
export const SparkIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <path d="M12 3.5v4M12 16.5v4M3.5 12h4M16.5 12h4M6 6l2.8 2.8M15.2 15.2L18 18M6 18l2.8-2.8M15.2 8.8L18 6" />
  </Svg>
)

export const TerminalIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <rect x="3" y="4.5" width="18" height="15" rx="1.5" />
    <path d="M7 9.5l3 2.5-3 2.5M12.5 15h4.5" />
  </Svg>
)

export const BoxIcon = ({ size }: IconProps) => (
  <Svg size={size}>
    <rect x="4.5" y="4.5" width="15" height="15" rx="1.5" />
  </Svg>
)

const PROVIDERS: Record<string, { label: string; Icon: (p: IconProps) => ReactNode }> = {
  claude: { label: 'Claude', Icon: SparkIcon },
  opencode: { label: 'OpenCode', Icon: TerminalIcon },
  fake: { label: 'Fake', Icon: BoxIcon },
}

// An unknown provider keeps the name the Node gave it: a blank or a guess would be worse.
export const providerLabel = (name: string): string => PROVIDERS[name]?.label ?? name

export function ProviderIcon({ name, size }: { name: string; size?: number }) {
  const Icon = PROVIDERS[name]?.Icon ?? BoxIcon
  return <Icon size={size} />
}

// The symbol and the name, both always shown: the icon is recognition, the word is the meaning.
export function ProviderBadge({ name, count }: { name: string; count?: number }) {
  return (
    <span className="provider" data-provider={name}>
      <ProviderIcon name={name} size={14} />
      <span>{providerLabel(name)}</span>
      {count !== undefined ? <span className="provider-count">{count}</span> : null}
    </span>
  )
}
