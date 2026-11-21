// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { AddStationDialog, Modal, PlayURLDialog } from "./Dialogs";
import { Service, type Station } from "../mygo";
import { useRadio } from "../store";
import { Toast } from "./Toast";
import { notifyError, useNotifications } from "../notifications";
vi.mock("../player", () => ({ player: {} }));
vi.mock("../mygo", () => ({
  Service: { addCustomStation: vi.fn(), search: vi.fn(), setLastSource: vi.fn() },
  events: {},
}));
afterEach(() => {
  cleanup();
  useRadio.setState(useRadio.getInitialState());
  useNotifications.setState({ notice: null });
  vi.resetAllMocks();
});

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

it.each(["add", "url"] as const)("does not close a reopened %s dialog when the old request completes", async (kind) => {
  let resolve!: () => void;
  const pending = new Promise<void>((done) => { resolve = done; });
  vi.mocked(Service.addCustomStation).mockImplementation(async () => { await pending; return {} as Station; });
  vi.mocked(Service.search).mockResolvedValue({ items: [], total: 0 });
  vi.mocked(Service.setLastSource).mockResolvedValue(undefined);
  useRadio.setState({ dialog: kind, playURL: vi.fn(() => pending) });
  function Harness() {
    const { dialog, openDialog } = useRadio();
    return <><button onClick={() => openDialog(kind)}>Reopen</button>
      {dialog === "add" && <AddStationDialog onClose={() => openDialog(null)} />}
      {dialog === "url" && <PlayURLDialog onClose={() => openDialog(null)} />}</>;
  }
  render(<Harness />);
  const old = screen.getByRole("dialog");
  if (kind === "add") fireEvent.change(screen.getByLabelText("Station name"), { target: { value: "Test" } });
  fireEvent.change(old.querySelectorAll("input")[kind === "add" ? 1 : 0]!, { target: { value: "https://test/live" } });
  fireEvent.submit(old.querySelector("form")!);
  fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
  fireEvent.click(screen.getByRole("button", { name: "Reopen" }));
  const current = screen.getByRole("dialog");
  await act(async () => resolve());
  expect(screen.getByRole("dialog")).toBe(current);
  expect(useRadio.getState().source).toBe("all");
});

it.each([
  { source: "all", dismiss: true, searches: false },
  { source: "custom", dismiss: true, searches: true },
  { source: "all", dismiss: false, searches: true },
] as const)("finishes an add from $source with dismissal=$dismiss", async ({ source, dismiss, searches }) => {
  const station = { stationuuid: "custom-test", name: "Test" } as Station;
  let resolve!: (station: Station) => void;
  vi.mocked(Service.addCustomStation).mockReturnValue(new Promise((done) => { resolve = done; }));
  vi.mocked(Service.search).mockResolvedValue({ items: [station], total: 1 });
  vi.mocked(Service.setLastSource).mockResolvedValue(undefined);
  useRadio.setState({ source, dialog: "add" });

  function Harness() {
    const { dialog, openDialog, openSettings } = useRadio();
    return <>
      <button onClick={() => openSettings(true)}>Settings</button>
      {dialog === "add" && <AddStationDialog onClose={() => openDialog(null)} />}
    </>;
  }
  render(<Harness />);
  fireEvent.change(screen.getByLabelText("Station name"), { target: { value: "Test" } });
  fireEvent.change(screen.getByRole("dialog").querySelectorAll("input")[1]!, { target: { value: "https://test/live" } });
  fireEvent.submit(screen.getByRole("dialog").querySelector("form")!);
  if (dismiss) {
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "Settings" }));
  }

  await act(async () => resolve(station));
  expect(useRadio.getState()).toMatchObject({
    source: dismiss ? source : "custom",
    settingsOpen: dismiss,
    dialog: null,
    items: searches ? [station] : [],
  });
  expect(Service.search).toHaveBeenCalledTimes(searches ? 1 : 0);
  expect(Service.setLastSource).toHaveBeenCalledTimes(dismiss ? 0 : 1);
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
