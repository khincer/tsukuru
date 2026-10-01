import { describe, expect, it, vi } from 'vitest'
import { coalesce } from './coalesce'

describe('coalesce', () => {
  it('runs one call in flight and one queued, merging later callers into the queued call', async () => {
    const fn = vi.fn(async () => {
      await new Promise((r) => setTimeout(r, 10))
      return 'run'
    })
    const wrapped = coalesce(fn)

    const p1 = wrapped()
    const p2 = wrapped()
    const p3 = wrapped()

    const [r1, r2, r3] = await Promise.all([p1, p2, p3])

    expect(fn).toHaveBeenCalledTimes(2)
    expect(r1).toBe('run')
    expect(r2).toBe('run')
    expect(r3).toBe('run')
  })

  it('starts the queued run only after the in-flight run finishes', async () => {
    let active = 0
    let maxActive = 0
    const fn = vi.fn(async () => {
      active++
      maxActive = Math.max(maxActive, active)
      await new Promise((r) => setTimeout(r, 5))
      active--
      return 'ok'
    })
    const wrapped = coalesce(fn)

    const p1 = wrapped()
    const p2 = wrapped()
    await Promise.all([p1, p2])

    expect(maxActive).toBe(1)
    expect(fn).toHaveBeenCalledTimes(2)
  })

  it('does not wedge after a rejection; the next call runs fresh', async () => {
    let fail = true
    const fn = vi.fn(async () => {
      if (fail) throw new Error('boom')
      return 'ok'
    })
    const wrapped = coalesce(fn)

    await expect(wrapped()).rejects.toThrow('boom')
    fail = false
    await expect(wrapped()).resolves.toBe('ok')

    expect(fn).toHaveBeenCalledTimes(2)
  })

  it('returns the queued result to callers that were merged', async () => {
    let n = 0
    const fn = vi.fn(async () => {
      n++
      await new Promise((r) => setTimeout(r, 5))
      return `result-${n}`
    })
    const wrapped = coalesce(fn)

    const p1 = wrapped()
    const p2 = wrapped()
    const p3 = wrapped()

    const r2 = await p2
    const r3 = await p3

    await expect(p1).resolves.toBe('result-1')
    expect(r2).toBe('result-2')
    expect(r3).toBe('result-2')
  })
})
