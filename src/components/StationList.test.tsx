// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { Profiler } from "react";
import { useRadio } from "../store";
import type { Station } from "../mygo";
import { StationList, StationRow } from "./StationList";

vi.mock("../player", () => ({ player: {} }));
vi.mock("../mygo", () => ({ Service: {}, events: {} }));

let observers: { callback: IntersectionObserverCallback; observe: ReturnType<typeof vi.fn>; disconnect: ReturnType<typeof vi.fn> }[];
const station = (id: string): Station => ({ stationuuid: id, name: id, tagsList: [] } as unknown as Station);

beforeEach(() => {
  observers = [];
  vi.stubGlobal("IntersectionObserver", class {
    observe = vi.fn();
    disconnect = vi.fn();
    constructor(callback: IntersectionObserverCallback) {
      observers.push({ callback, observe: this.observe, disconnect: this.disconnect });
    }
  });
  vi.stubGlobal("CSS", { escape: (value: string) => value });
  Element.prototype.scrollIntoView = vi.fn();
  useRadio.setState({ items: [], total: 0, loading: false, loadingMore: false,
    query: "", country: "", language: "", tag: "", minBitrate: 0, searchError: "", sort: "popularity", source: "all",
    loadMore: vi.fn().mockResolvedValue(undefined), playStation: vi.fn().mockResolvedValue(undefined),
    refresh: vi.fn().mockResolvedValue(undefined), clearSearch: vi.fn(),
    toggleFavorite: vi.fn().mockResolvedValue(undefined) });
});

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("shows a random sample without observing infinite scroll", () => {
  useRadio.setState({ sort: "random", items: [station("a")], total: 500 });
  render(<StationList />);
  expect(observers).toHaveLength(0);
  expect(screen.getByText("Random sample: 1 of 500")).toBeTruthy();
});

it("only renders the affected playback rows in a 500-row list", () => {
  const rows = Array.from({ length: 500 }, (_, i) => station(String(i)));
  useRadio.setState({ station: rows[0], playState: "paused", source: "all" });
  const committed = vi.fn();
  render(<>{rows.map((s) => <Profiler key={s.stationuuid} id={s.stationuuid} onRender={committed}>
    <StationRow station={s} selected={false} />
  </Profiler>)}</>);
  committed.mockClear();
  act(() => useRadio.setState({ playState: "playing" }));
  expect(committed.mock.calls.map(([id]) => id)).toEqual(["0"]);
  committed.mockClear();
  act(() => useRadio.setState({ station: rows[1], playState: "connecting" }));
  expect(committed.mock.calls.map(([id]) => id)).toEqual(["0", "1"]);
});

it("keeps delisted history playable and allows removing its records", () => {
  const removeHistory = vi.fn().mockResolvedValue(undefined);
  useRadio.setState({ source: "history", items: [{ ...station("old"), inactive: true }], total: 1, removeHistory });
  render(<StationList />);
  expect(screen.getByText("Delisted")).toBeTruthy();
  fireEvent.click(screen.getByText("old"));
  expect(useRadio.getState().playStation).toHaveBeenCalledOnce();
  fireEvent.click(screen.getByTitle("Remove this station from history"));
  expect(removeHistory).toHaveBeenCalledWith(expect.objectContaining({ stationuuid: "old" }));
  expect(useRadio.getState().playStation).toHaveBeenCalledOnce();
});

it("observes a sentinel appearing after an empty/loading render, including refresh", () => {
  render(<StationList />);
  expect(observers).toHaveLength(0);
  act(() => useRadio.setState({ loading: true }));
  act(() => useRadio.setState({ loading: false, items: [station("a")], total: 3 }));
  expect(observers).toHaveLength(1);
  expect(observers[0]!.observe).toHaveBeenCalledWith(expect.any(HTMLElement));
  act(() => observers[0]!.callback([{ isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver));
  expect(useRadio.getState().loadMore).toHaveBeenCalledTimes(1);
  act(() => useRadio.setState({ loading: true, items: [] }));
  expect(observers[0]!.disconnect).toHaveBeenCalled();
  act(() => useRadio.setState({ loading: false, items: [station("b")], total: 2 }));
  expect(observers).toHaveLength(2);
});

it("keeps arrow navigation on row buttons without playing on their Enter", () => {
  useRadio.setState({ items: [station("a"), station("b")], total: 2 });
  render(<StationList />);
  const heart = screen.getAllByTitle("Favorite")[0]!;
  fireEvent.keyDown(heart, { key: "ArrowDown" });
  fireEvent.keyDown(heart, { key: "Enter" });
  expect(useRadio.getState().playStation).not.toHaveBeenCalled();
  fireEvent.keyDown(screen.getByLabelText("Station list"), { key: "Enter" });
  expect(useRadio.getState().playStation).toHaveBeenCalledWith(expect.objectContaining({ stationuuid: "a" }));
});

it("shows local flag artwork beside the station's country label", () => {
  const germany = { ...station("a"), countrycode: "de", country: "Germany" } as Station;
  useRadio.setState({ items: [germany], total: 1 });
  render(<StationList />);
  const row = document.querySelector('[data-uuid="a"]')!;
  expect(row.querySelectorAll('img[alt=""]')).toHaveLength(1);
  expect(row.textContent).toContain("Germany");
  expect(row.innerHTML).not.toMatch(/[\u{1F1E6}-\u{1F1FF}]/u);
});

// Failed searches used to look like an empty catalog, without a retry action.
it("retries a failed search and clears active filters from an empty result", () => {
  useRadio.setState({ searchError: "SQLite unavailable" });
  render(<StationList />);
  expect(screen.getByRole("alert").textContent).toContain("SQLite unavailable");
  fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  expect(useRadio.getState().refresh).toHaveBeenCalledOnce();
  act(() => useRadio.setState({ searchError: "", query: "missing" }));
  fireEvent.click(screen.getByRole("button", { name: "Clear search and filters" }));
  expect(useRadio.getState().clearSearch).toHaveBeenCalledOnce();
});

it("retries a failed page without losing rows or automatically fetching again", () => {
  useRadio.setState({ searchError: "Page failed", items: [station("a")], total: 2 });
  render(<StationList />);
  expect(screen.getByText("a")).toBeTruthy();
  expect(observers).toHaveLength(0);
  fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  expect(useRadio.getState().loadMore).toHaveBeenCalledOnce();
  expect(useRadio.getState().refresh).not.toHaveBeenCalled();
});

it("clamps virtual scroll range when item count shrinks after deep scroll and keeps sentinel outside padded rows", () => {
  const getter = vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(480);
  try {
    const rows = Array.from({ length: 500 }, (_, i) => station(String(i)));
    useRadio.setState({ items: rows, total: 600 });
    render(<StationList />);
    const list = screen.getByRole("listbox");
    fireEvent.scroll(list, { target: { scrollTop: 28_000 } });
    expect(screen.queryAllByRole("option").length).toBeGreaterThan(0);

    // Shrink list from 500 to 100 items while scrolled far down: must immediately render valid rows.
    act(() => useRadio.setState({ items: rows.slice(0, 100), total: 100 }));
    expect(screen.queryAllByRole("option").length).toBeGreaterThan(0);
    // Sentinel (observed on 600-total render) must sit after the virtualized padded container, not inside it.
    const observedSentinel = observers[0]?.observe.mock.calls[0]?.[0] as HTMLElement | undefined;
    expect(observedSentinel?.previousElementSibling?.getAttribute("style")).toContain("padding-top");
  } finally {
    getter.mockRestore();
  }
});
