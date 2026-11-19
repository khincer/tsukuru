import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import {
  BackIcon,
  BoxIcon,
  FolderIcon,
  GitIcon,
  InboxIcon,
  PencilIcon,
  PlusIcon,
  ProjectsIcon,
  ProviderBadge,
  providerLabel,
  RefreshIcon,
  SendIcon,
  SettingsIcon,
  SparkIcon,
  StopIcon,
  TerminalIcon,
  TrashIcon,
} from './icons'

const ALL = { BackIcon, BoxIcon, FolderIcon, GitIcon, InboxIcon, PencilIcon, PlusIcon, ProjectsIcon, RefreshIcon, SendIcon, SettingsIcon, SparkIcon, StopIcon, TerminalIcon, TrashIcon }

it.each(Object.entries(ALL))('%s is a hidden, stroked, unfilled line icon (design.md 18)', (_, Icon) => {
  const { container } = render(<Icon />)
  const svg = container.querySelector('svg') as SVGSVGElement
  expect(svg).not.toBeNull()
  expect(svg.getAttribute('aria-hidden')).toBe('true')
  expect(svg.getAttribute('focusable')).toBe('false')
  expect(svg.getAttribute('fill')).toBe('none')
  expect(svg.getAttribute('stroke')).toBe('currentColor')
  const width = Number(svg.getAttribute('stroke-width'))
  expect(width).toBeGreaterThanOrEqual(1.5)
  expect(width).toBeLessThanOrEqual(2)
  // drawn from elements, never from a markup string or a fetched sprite
  expect(svg.querySelector('use, image, foreignObject')).toBeNull()
  expect(svg.children.length).toBeGreaterThan(0)
})

it('a provider badge pairs a neutral symbol with the provider name as text', () => {
  const { container, unmount } = render(<ProviderBadge name="claude" count={2} />)
  expect(screen.getByText('Claude')).toBeInTheDocument()
  expect(screen.getByText('2')).toBeInTheDocument()
  expect(container.querySelector('[data-provider="claude"] svg')).not.toBeNull()
  unmount()
  render(<ProviderBadge name="opencode" />)
  expect(screen.getByText('OpenCode')).toBeInTheDocument()
})

it('an unknown provider keeps its own name and a neutral icon', () => {
  expect(providerLabel('codex')).toBe('codex')
  const { container } = render(<ProviderBadge name="codex" />)
  expect(screen.getByText('codex')).toBeInTheDocument()
  expect(container.querySelector('svg')).not.toBeNull()
})
