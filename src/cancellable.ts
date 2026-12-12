import type { CallOptions, Cancellable } from "mygo-runtime";

/**
 * Invokes a bound MyGo method with an AbortSignal when supported by the
 * generated client, falling back to a direct call for plain test mocks.
 */
export function callWithSignal<A extends unknown[], R>(
  fn: Cancellable<A, R> | ((...args: A) => Promise<R>),
  signal: AbortSignal,
  ...args: A
): Promise<R> {
  if ("with" in fn && typeof fn.with === "function") {
    return fn.with({ signal } satisfies CallOptions)(...args);
  }
  return fn(...args);
}

export function isAbortError(err: unknown): boolean {
  return (
    (typeof DOMException !== "undefined" && err instanceof DOMException && err.name === "AbortError") ||
    (err instanceof Error && err.name === "AbortError")
  );
}
