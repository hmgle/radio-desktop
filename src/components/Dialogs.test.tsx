// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { AddStationDialog, Modal, PlayURLDialog } from "./Dialogs";
import { Service } from "../mygo";
import { useRadio } from "../store";
import { Toast } from "./Toast";
import { notifyError, useNotifications } from "../notifications";
vi.mock("../player", () => ({ player: {} }));
vi.mock("../mygo", () => ({ Service: { addCustomStation: vi.fn() }, events: {} }));
afterEach(() => { cleanup(); useNotifications.setState({ notice: null }); });

it("restores trigger focus after closing a dialog with autofocus", () => {
  function Harness() {
    const [open, setOpen] = useState(false);
    return <><button onClick={() => setOpen(true)}>Open</button>{open && <AddStationDialog onClose={() => setOpen(false)} />}</>;
  }
  render(<Harness />);
  const trigger = screen.getByRole("button", { name: "Open" });
  trigger.focus();
  fireEvent.click(trigger);
  expect(document.activeElement).toBe(screen.getByPlaceholderText("Station name"));
  fireEvent.keyDown(document.activeElement!, { key: "Escape" });
  expect(document.activeElement).toBe(trigger);
});

it("includes links in modal tab wrapping while skipping negative tabindex controls", () => {
  render(<Modal title="Help" onClose={() => {}}>
    <button>First</button><a href="https://example.com/help">Help link</a>
    <a href="https://example.com/skip" tabIndex={-1}>Skip</a>
    <details><summary tabIndex={-1}>Skip details</summary><p>Explanation</p></details>
  </Modal>);
  const first = screen.getByRole("button", { name: "First" });
  const link = screen.getByRole("link", { name: "Help link" });
  expect(document.activeElement).toBe(first);
  fireEvent.keyDown(first, { key: "Tab", shiftKey: true });
  expect(document.activeElement).toBe(link);
  fireEvent.keyDown(link, { key: "Tab" });
  expect(document.activeElement).toBe(first);
});

it.each(["add", "url"])("does not close a new dialog after a dismissed %s request completes", async (kind) => {
  let resolve!: () => void;
  const pending = new Promise<void>((done) => { resolve = done; });
  vi.mocked(Service.addCustomStation).mockImplementation(async () => { await pending; return {} as never; });
  useRadio.setState({ source: "custom", refresh: vi.fn().mockResolvedValue(undefined), playURL: vi.fn(() => pending) });
  function Harness() {
    const [dialog, setDialog] = useState<string | null>(kind);
    return <><button onClick={() => setDialog("url")}>Open URL</button>
      {dialog === "add" && <AddStationDialog onClose={() => setDialog(null)} />}
      {dialog === "url" && <PlayURLDialog onClose={() => setDialog(null)} />}</>;
  }
  render(<Harness />);
  const old = screen.getByRole("dialog");
  if (kind === "add") fireEvent.change(screen.getByLabelText("Station name"), { target: { value: "Test" } });
  fireEvent.change(old.querySelectorAll("input")[kind === "add" ? 1 : 0]!, { target: { value: "https://test/live" } });
  fireEvent.submit(old.querySelector("form")!);
  fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
  fireEvent.click(screen.getByRole("button", { name: "Open URL" }));
  const current = screen.getByRole("dialog");
  await act(async () => resolve());
  expect(screen.getByRole("dialog")).toBe(current);
});

it("keeps global message actions inside the modal keyboard scope", () => {
  render(<><Toast /><Modal title="Help" onClose={() => {}}><button>First</button></Modal></>);
  const first = screen.getByRole("button", { name: "First" });
  expect(document.activeElement).toBe(first);
  act(() => notifyError("Database busy", () => {}));
  const status = screen.getAllByRole("status").find((node) => node.textContent?.includes("Database busy"))!;
  expect(screen.getByRole("dialog").contains(status)).toBe(true);
  expect(document.activeElement).toBe(first);
  fireEvent.keyDown(first, { key: "Tab", shiftKey: true });
  expect(document.activeElement?.textContent).toBe("Error details");
  fireEvent.keyDown(document.activeElement!, { key: "Tab" });
  expect(document.activeElement).toBe(first);
  screen.getByRole("button", { name: "Retry" }).focus();
  expect(document.activeElement?.textContent).toBe("Retry");
});
