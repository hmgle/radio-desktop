// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { Service, type LocalControlSetup } from "../mygo";
import { SettingsPage } from "./SettingsPage";
import { LocalControlSettings } from "./LocalControlSettings";
import { useSettingsNav } from "./settingsNav";

vi.mock("../player", () => ({ player: {} }));
vi.mock("../mygo", () => ({
  Service: { getLocalControlSetup: vi.fn(), copyText: vi.fn() },
  events: {},
}));

const setup: LocalControlSetup = {
  cliCommand: "'/My Apps/radio-desktop' ctl status --json",
  mcpConfig: JSON.stringify({ mcpServers: { "radio-desktop": { command: "/My Apps/radio-desktop", args: ["mcp"] } } }),
};

beforeEach(() => {
  vi.mocked(Service.getLocalControlSetup).mockResolvedValue(setup);
  vi.mocked(Service.copyText).mockResolvedValue(undefined);
  useSettingsNav.setState({ category: "network", searchQuery: "" });
});
afterEach(() => {
  cleanup();
  vi.resetAllMocks();
  vi.unstubAllGlobals();
});

it("copies the two backend examples from Settings only on request and announces each result", async () => {
  render(<SettingsPage />);
  const cli = await screen.findByRole("button", { name: "Copy CLI command" });
  const mcp = screen.getByRole("button", { name: "Copy MCP configuration" });
  expect(Service.copyText).not.toHaveBeenCalled();
  fireEvent.click(cli);
  expect((mcp as HTMLButtonElement).disabled).toBe(true);
  await screen.findByText("CLI command copied.");
  expect(Service.copyText).toHaveBeenNthCalledWith(1, setup.cliCommand);
  fireEvent.click(mcp);
  await screen.findByText("MCP configuration copied.");
  expect(screen.queryByText("CLI command copied.")).toBeNull();
  expect(Service.copyText).toHaveBeenNthCalledWith(2, setup.mcpConfig);
  expect(Service.copyText).toHaveBeenCalledTimes(2);
});

it("hides local control when the platform has no IPC", async () => {
  vi.mocked(Service.getLocalControlSetup).mockResolvedValue(null);
  await act(async () => { render(<LocalControlSettings />); });
  expect(Service.getLocalControlSetup).toHaveBeenCalled();
  expect(screen.queryByText("Local control and AI access")).toBeNull();
  expect(screen.queryByRole("button")).toBeNull();
});

it("reports lookup errors without showing internal diagnostics or broken examples", async () => {
  vi.mocked(Service.getLocalControlSetup).mockRejectedValue(new Error("/private/path"));
  render(<LocalControlSettings />);
  expect((await screen.findByRole("alert")).textContent).toContain("executable path");
  expect(screen.queryByText(/private/)).toBeNull();
  expect(screen.queryByRole("button")).toBeNull();
});

it("offers the requested text for manual copying if both clipboard APIs fail", async () => {
  vi.mocked(Service.copyText).mockRejectedValueOnce(new Error("unavailable"));
  vi.stubGlobal("navigator", { clipboard: { writeText: vi.fn().mockRejectedValue(new Error("denied")) } });
  render(<LocalControlSettings />);
  fireEvent.click(await screen.findByRole("button", { name: "Copy MCP configuration" }));
  expect((await screen.findByRole("alert")).textContent).toContain("clipboard");
  const text = screen.getByRole("textbox") as HTMLTextAreaElement;
  expect(text.value).toBe(setup.mcpConfig);
  expect(text.getAttribute("spellcheck")).toBe("false");
  fireEvent.click(screen.getByRole("button", { name: "Copy CLI command" }));
  await screen.findByText("CLI command copied.");
  expect(screen.queryByRole("textbox")).toBeNull();
});
