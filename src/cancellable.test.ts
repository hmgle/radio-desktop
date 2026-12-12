import { describe, expect, it, vi } from "vitest";
import type { CallOptions, Cancellable } from "mygo-runtime";
import { callWithSignal, isAbortError } from "./cancellable";

describe("callWithSignal", () => {
  it("uses .with({ signal }) when the bound method supports cancellation", async () => {
    let seenSignal: AbortSignal | undefined;
    const inner = vi.fn(async (arg: string) => arg.toUpperCase());
    const bound = Object.assign(inner, {
      with(options: CallOptions) {
        seenSignal = options.signal;
        return inner;
      },
    }) as unknown as Cancellable<[string], string>;

    const controller = new AbortController();
    const res = await callWithSignal(bound, controller.signal, "jazz");
    expect(res).toBe("JAZZ");
    expect(seenSignal).toBe(controller.signal);
  });

  it("falls back to direct calls for plain mock functions", async () => {
    const fn = vi.fn(async (a: number, b: number) => a + b);
    const controller = new AbortController();
    expect(await callWithSignal(fn, controller.signal, 2, 3)).toBe(5);
    expect(fn).toHaveBeenCalledWith(2, 3);
  });

  it("detects AbortError values", () => {
    expect(isAbortError(new DOMException("aborted", "AbortError"))).toBe(true);
    const err = new Error("canceled");
    err.name = "AbortError";
    expect(isAbortError(err)).toBe(true);
    expect(isAbortError(new Error("boom"))).toBe(false);
  });
});
