// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { Toast } from "./Toast";
import { notifyError, useNotifications } from "../notifications";

beforeEach(() => { vi.useFakeTimers(); useNotifications.setState({ notice: null }); });
afterEach(() => { cleanup(); vi.useRealTimers(); });

it("dismisses after four seconds without stealing focus", () => {
  render(<><input aria-label="Editing" /><Toast /></>);
  const input = screen.getByLabelText("Editing");
  input.focus();
  act(() => notifyError("Database busy"));
  expect(document.activeElement).toBe(input);
  expect(screen.getByRole("status").textContent).toContain("Could not complete the action.");
  act(() => vi.advanceTimersByTime(4000));
  expect(screen.queryByRole("status")).toBeNull();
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
  expect(screen.getByRole("status")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Dismiss message" }));
  expect(screen.queryByRole("status")).toBeNull();
});

it("retries and displays a new failure if the retry rejects", async () => {
  const retry = vi.fn().mockRejectedValue(new Error("Still busy"));
  render(<Toast />);
  act(() => notifyError("Busy", retry));
  await act(async () => fireEvent.click(screen.getByRole("button", { name: "Retry" })));
  expect(retry).toHaveBeenCalledOnce();
  expect(screen.getByRole("status").textContent).toContain("Still busy");
});
