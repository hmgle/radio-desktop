// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { Toast } from "./Toast";
import { notifyError, useNotifications } from "../notifications";

beforeEach(() => { vi.useFakeTimers(); useNotifications.setState({ notice: null, pendingBackground: null }); });
afterEach(() => { cleanup(); vi.useRealTimers(); });

it("dismisses after four seconds without stealing focus", () => {
  render(<><input aria-label="Editing" /><Toast /></>);
  const input = screen.getByLabelText("Editing");
  input.focus();
  act(() => notifyError("Database busy"));
  expect(document.activeElement).toBe(input);
  const status = screen.getByRole("status");
  expect(status.textContent).toContain("Could not complete the action. Database busy");
  expect(status.getAttribute("aria-atomic")).toBe("true");
  act(() => vi.advanceTimersByTime(4000));
  expect(screen.getByRole("status").textContent).toBe("");
});

it("pauses while reading details and replaces older notices safely", () => {
  render(<Toast />);
  act(() => notifyError("First"));
  act(() => vi.advanceTimersByTime(2000));
  act(() => notifyError("Second"));
  act(() => vi.advanceTimersByTime(2000));
  expect(screen.getByRole("status").textContent).toContain("Second");
  const details = screen.getByText("Error details").parentElement as HTMLDetailsElement;
  act(() => { details.open = true; fireEvent(details, new Event("toggle")); });
  act(() => vi.advanceTimersByTime(10000));
  expect(screen.getByRole("status").textContent).toContain("Second");
  fireEvent.click(screen.getByRole("button", { name: "Dismiss message" }));
  expect(screen.getByRole("status").textContent).toBe("");
});

it("retries and displays a new failure if the retry rejects", async () => {
  const retry = vi.fn().mockRejectedValue(new Error("Still busy"));
  render(<Toast />);
  act(() => notifyError("Busy", retry));
  await act(async () => fireEvent.click(screen.getByRole("button", { name: "Retry" })));
  expect(retry).toHaveBeenCalledOnce();
  expect(screen.getByRole("status").textContent).toContain("Still busy");
});

it.each(["dismiss", "retry", "replace"] as const)("restores focus when a focused notice is removed by %s", async (action) => {
  const retry = vi.fn().mockResolvedValue(undefined);
  render(<><button>Trigger</button><Toast /></>);
  const trigger = screen.getByRole("button", { name: "Trigger" });
  trigger.focus();
  act(() => notifyError("Busy", retry));
  const control = screen.getByRole("button", { name: action === "dismiss" ? "Dismiss message" : "Retry" });
  act(() => control.focus());
  expect(document.activeElement).toBe(control);
  if (action === "replace") act(() => notifyError("New error"));
  else await act(async () => fireEvent.click(control));
  expect(document.activeElement).toBe(trigger);
  if (action === "retry") expect(retry).toHaveBeenCalledOnce();
});

it("preserves a retryable action while background failures arrive", async () => {
  const retry = vi.fn().mockResolvedValue(undefined);
  render(<Toast />);
  act(() => notifyError("Could not save", retry));
  act(() => notifyError("First sync failure", undefined, "background"));
  act(() => notifyError("Latest sync failure", undefined, "background"));
  expect(screen.getByRole("status").textContent).toContain("Could not save");
  await act(async () => fireEvent.click(screen.getByRole("button", { name: "Retry" })));
  expect(retry).toHaveBeenCalledOnce();
  expect(screen.getByRole("status").textContent).toContain("Latest sync failure");
  act(() => vi.advanceTimersByTime(4000));
  expect(screen.getByRole("status").textContent).toBe("");
});
