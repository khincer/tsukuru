import { coalesce } from "./coalesce";

const deferred = () => {
  let resolve!: (v: number) => void;
  const promise = new Promise<number>((r) => (resolve = r));
  return { promise, resolve };
};

it("runs once at a time and folds every call made meanwhile into one follow-up run", async () => {
  const gates = [deferred(), deferred()];
  let runs = 0;
  const load = coalesce(() => gates[runs++]!.promise);

  const first = load();
  const second = load();
  const third = load();
  expect(runs).toBe(1);

  gates[0]!.resolve(10);
  expect(await first).toBe(10);
  await Promise.resolve();
  expect(runs).toBe(2); // one follow-up for both late callers, not two

  gates[1]!.resolve(20);
  expect([await second, await third]).toEqual([20, 20]);
});

it("a failed run still lets the next call start, and rejects only its own caller", async () => {
  let n = 0;
  const load = coalesce(async () => {
    if (n++ === 0) throw new Error("boom");
    return n;
  });
  await expect(load()).rejects.toThrow("boom");
  expect(await load()).toBe(2);
});
