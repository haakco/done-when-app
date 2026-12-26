// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router";
import type { DoneWhenData, ItemMeta } from "../data";
import { LinksAndExpiry } from "./OwnerSettings";

afterEach(cleanup);

function renderSettings(meta: ItemMeta) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const data = {
    replaceShareLink: vi.fn(),
    setExpiry: vi.fn(),
  } as unknown as DoneWhenData;
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <LinksAndExpiry data={data} access={{ item: meta.itemUuid }} kind="counter" meta={meta} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("LinksAndExpiry", () => {
  it("shows non-expiring message and hides expiry form for account-owned items", () => {
    renderSettings({
      itemUuid: "item-1",
      role: "owner",
      ownership: "yours",
      idleExpirySeconds: 604800,
      expiresAt: "",
      updatedAt: "2026-12-26T00:00:00Z",
      links: [],
    });

    expect(screen.getByText("Kept in your account until you delete it.")).toBeTruthy();
    expect(screen.queryByLabelText(/Delete after/)).toBeNull();
    expect(screen.queryByRole("button", { name: /Save expiry/ })).toBeNull();
  });

  it("shows expiry date and form for anonymous items", () => {
    renderSettings({
      itemUuid: "item-2",
      role: "owner",
      ownership: "unowned",
      idleExpirySeconds: 604800,
      expiresAt: "2027-01-02T00:00:00Z",
      updatedAt: "2026-12-26T00:00:00Z",
      links: [],
    });

    expect(screen.getByText(/Deleted on/)).toBeTruthy();
    expect(screen.getByLabelText(/Delete after/)).toBeTruthy();
    expect(screen.getByRole("button", { name: /Save expiry/ })).toBeTruthy();
  });
});
