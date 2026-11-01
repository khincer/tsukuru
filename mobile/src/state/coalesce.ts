// Ported verbatim from web/src/state/coalesce.ts.
// Coalesce concurrent calls to an async function: at most one run in flight and
// one queued run. Callers that arrive while a run is in flight are merged into
// the single queued run and all receive its result.
export function coalesce<T>(fn: () => Promise<T>): () => Promise<T> {
  let running = false
  let queued: Array<{ resolve: (value: T) => void; reject: (reason: unknown) => void }> | null = null

  return () => {
    if (!running) {
      running = true
      return run()
    }
    if (!queued) queued = []
    return new Promise<T>((resolve, reject) => {
      queued!.push({ resolve, reject })
    })
  }

  async function run(): Promise<T> {
    try {
      const result = await fn()
      chainNext()
      return result
    } catch (reason) {
      chainNext()
      throw reason
    }
  }

  function chainNext() {
    const waiters = queued
    queued = null
    if (waiters) {
      run().then(
        (value) => waiters.forEach((w) => w.resolve(value)),
        (reason) => waiters.forEach((w) => w.reject(reason)),
      )
    } else {
      running = false
    }
  }
}
