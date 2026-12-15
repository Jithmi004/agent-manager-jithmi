/**
 * Copyright (c) 2026, Choreo Labs LLC. (https://choreolabs.com).
 *
 * Choreo Labs LLC licenses this file to you under the Apache License,
 * Version 2.0 (the "License"); you may not use this file except
 * in compliance with the License.
 * You may obtain a copy of the License at
 *
 * http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing,
 * software distributed under the License is distributed on an
 * "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
 * KIND, either express or implied.  See the License for the
 * specific language governing permissions and limitations
 * under the License.
 */

import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { describe, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "../../test-utils/render-hook";

const { pushSnackBar, logout, track, markSessionExpired } = vi.hoisted(() => ({
  pushSnackBar: vi.fn(),
  logout: vi.fn(),
  track: vi.fn(),
  markSessionExpired: vi.fn(),
}));
vi.mock("@agent-management-platform/views", () => ({
  useSnackBar: () => ({ pushSnackBar }),
}));
vi.mock("@agent-management-platform/auth", () => ({
  useAuthHooks: () => ({ getToken: async () => "t", isAuthenticated: true, logout }),
}));
vi.mock("./telemetry", () => ({
  ConsoleAction: { ErrorShown: "error-shown" },
  markSessionExpired,
  useTrack: () => ({ track }),
}));
const getRuntimeConfig = vi.hoisted(() => vi.fn());
vi.mock("../apis/runtime-config", () => ({ getRuntimeConfig }));
vi.mock("../apis/shadow-agents", () => ({
  createShadowConnection: vi.fn(async (body: { name: string }) => {
    if (body.name === "taken") {
      throw Object.assign(new Error("HTTP error! status: 409"), { status: 409 });
    }
    return { id: "c9", name: body.name };
  }),
  deleteShadowConnection: vi.fn(async () => undefined),
  deleteShadowFinding: vi.fn(async () => undefined),
  deleteShadowScan: vi.fn(async () => undefined),
  listShadowScans: vi.fn(async () => ({ scans: [], total: 0, limit: 10, offset: 20 })),
  uploadShadowScanResults: vi.fn(async () => {
    throw Object.assign(new Error("the scan is not waiting for results"), { status: 409 });
  }),
}));

import {
  deleteShadowConnection,
  deleteShadowFinding,
  deleteShadowScan,
  listShadowScans,
} from "../apis/shadow-agents";
import {
  useCreateShadowConnection,
  useDeleteShadowConnection,
  useDeleteShadowScan,
  useDeleteUnmanagedAgent,
  useShadowScanDirectUploadEnabled,
  useShadowScans,
  useUploadShadowScanResults,
} from "./shadow-agents";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

describe("useDeleteShadowConnection", () => {
  it("drops the deleted connection from the cached list before the refetch", async () => {
    const key = ["shadow-agents", "connections", "o"];
    const qc = new QueryClient();
    qc.setQueryData(key, { connections: [{ id: "a" }, { id: "b" }] });
    // Hold the refetch so the assertion sees the cache before it completes.
    const invalidate = vi.spyOn(qc, "invalidateQueries").mockImplementation(async () => undefined);
    const result = {} as { current: ReturnType<typeof useDeleteShadowConnection> };
    const Probe = () => {
      result.current = useDeleteShadowConnection("o");
      return null;
    };
    const root = createRoot(document.createElement("div"));
    await act(async () =>
      root.render(createElement(QueryClientProvider, { client: qc }, createElement(Probe))),
    );

    await act(async () => {
      await result.current.mutateAsync("a");
    });

    expect(deleteShadowConnection).toHaveBeenCalledWith("a", expect.any(Function));
    expect(qc.getQueryData(key)).toEqual({ connections: [{ id: "b" }] });
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["shadow-agents"] });
    act(() => root.unmount());
  });
});

describe("useCreateShadowConnection", () => {
  const run = async (name: string, options?: { silent?: boolean }) => {
    const qc = new QueryClient();
    vi.spyOn(qc, "invalidateQueries").mockImplementation(async () => undefined);
    const result = {} as { current: ReturnType<typeof useCreateShadowConnection> };
    const Probe = () => {
      result.current = useCreateShadowConnection("o", options);
      return null;
    };
    const root = createRoot(document.createElement("div"));
    await act(async () =>
      root.render(createElement(QueryClientProvider, { client: qc }, createElement(Probe))),
    );
    await act(async () => {
      await result.current
        .mutateAsync({ name, provider: "custom", endpoints: {}, settings: {} })
        .catch(() => undefined);
    });
    act(() => root.unmount());
  };

  it("shows a notice on success and on failure by default", async () => {
    pushSnackBar.mockClear();
    await run("Your inventory");
    expect(pushSnackBar).toHaveBeenCalledWith({
      message: "Source created successfully",
      type: "success",
    });
    pushSnackBar.mockClear();
    await run("taken");
    expect(pushSnackBar).toHaveBeenCalledWith(expect.objectContaining({ type: "error" }));
  });

  it("shows no notice with silent: the caller reports the outcome", async () => {
    pushSnackBar.mockClear();
    await run("Your inventory", { silent: true });
    await run("taken", { silent: true });
    expect(pushSnackBar).not.toHaveBeenCalled();
  });
});

describe("useUploadShadowScanResults", () => {
  it("refreshes the scans when the upload is refused too", async () => {
    const qc = new QueryClient();
    const invalidate = vi.spyOn(qc, "invalidateQueries").mockImplementation(async () => undefined);
    const result = {} as { current: ReturnType<typeof useUploadShadowScanResults> };
    const Probe = () => {
      result.current = useUploadShadowScanResults();
      return null;
    };
    const root = createRoot(document.createElement("div"));
    await act(async () =>
      root.render(createElement(QueryClientProvider, { client: qc }, createElement(Probe))),
    );

    await act(async () => {
      await result.current
        .mutateAsync({
          scanId: "s",
          results: { complete: true, scannedRepositories: [], failedRepositories: [], agents: [] },
        })
        .catch(() => undefined);
    });

    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["shadow-agents"] });
    act(() => root.unmount());
  });
});

describe("useShadowScans", () => {
  it("asks for the page it is given and keys the cache by it", async () => {
    const qc = new QueryClient();
    const Probe = () => {
      useShadowScans("o", { limit: 10, offset: 20 });
      return null;
    };
    const root = createRoot(document.createElement("div"));
    await act(async () =>
      root.render(createElement(QueryClientProvider, { client: qc }, createElement(Probe))),
    );

    expect(listShadowScans).toHaveBeenCalledWith(expect.any(Function), {
      limit: 10,
      offset: 20,
    });
    expect(
      qc.getQueryData(["shadow-agents", "scans", "o", { limit: 10, offset: 20 }]),
    ).toMatchObject({ offset: 20 });
    act(() => root.unmount());
  });
});

describe("useDeleteShadowScan", () => {
  it("deletes the scan and refreshes the rest, but not the deleted scan's queries", async () => {
    const qc = new QueryClient();
    const invalidate = vi.spyOn(qc, "invalidateQueries").mockImplementation(async () => undefined);
    const result = {} as { current: ReturnType<typeof useDeleteShadowScan> };
    const Probe = () => {
      result.current = useDeleteShadowScan("o");
      return null;
    };
    const root = createRoot(document.createElement("div"));
    await act(async () =>
      root.render(createElement(QueryClientProvider, { client: qc }, createElement(Probe))),
    );

    await act(async () => {
      await result.current.mutateAsync("s1");
    });

    expect(deleteShadowScan).toHaveBeenCalledWith("s1", expect.any(Function));
    const filters = invalidate.mock.lastCall?.[0] as unknown as {
      queryKey: unknown[];
      predicate: (q: { queryKey: unknown[] }) => boolean;
    };
    expect(filters.queryKey).toEqual(["shadow-agents"]);
    const refreshed = (queryKey: unknown[]) => filters.predicate({ queryKey });
    expect(refreshed(["shadow-agents", "scans", "o", { limit: 20, offset: 0 }])).toBe(true);
    expect(refreshed(["shadow-agents", "summary", "o"])).toBe(true);
    expect(refreshed(["shadow-agents", "scans", "o", "s2"])).toBe(true);
    expect(refreshed(["shadow-agents", "scans", "o", "s1"])).toBe(false);
    expect(refreshed(["shadow-agents", "findings", "o", { scanId: "s1" }])).toBe(false);
    act(() => root.unmount());
  });
});

describe("useDeleteUnmanagedAgent", () => {
  const run = async (fail?: Error) => {
    vi.mocked(deleteShadowFinding).mockReset().mockImplementation(async () => {
      if (fail) throw fail;
    });
    pushSnackBar.mockClear();
    const qc = new QueryClient();
    const invalidate = vi.spyOn(qc, "invalidateQueries").mockImplementation(async () => undefined);
    const result = {} as { current: ReturnType<typeof useDeleteUnmanagedAgent> };
    const Probe = () => {
      result.current = useDeleteUnmanagedAgent("o");
      return null;
    };
    const root = createRoot(document.createElement("div"));
    await act(async () =>
      root.render(createElement(QueryClientProvider, { client: qc }, createElement(Probe))),
    );
    let error: unknown;
    await act(async () => {
      await result.current.mutateAsync("f1").catch((e: unknown) => {
        error = e;
      });
    });
    act(() => root.unmount());
    const filters = invalidate.mock.lastCall?.[0] as unknown as {
      queryKey: unknown[];
      predicate: (q: { queryKey: unknown[] }) => boolean;
    };
    return { error, filters, refreshed: (queryKey: unknown[]) => filters.predicate({ queryKey }) };
  };
  const status = (s: number) => Object.assign(new Error(`status ${s}`), { status: s });

  it("deletes the agent and refreshes the lists, but not the deleted agent's page", async () => {
    const { error, filters, refreshed } = await run();
    expect(error).toBeUndefined();
    expect(deleteShadowFinding).toHaveBeenCalledWith("f1", expect.any(Function));
    expect(filters.queryKey).toEqual(["shadow-agents"]);
    expect(refreshed(["shadow-agents", "findings", "o", { management: "unmanaged" }])).toBe(true);
    expect(refreshed(["shadow-agents", "summary", "o"])).toBe(true);
    expect(refreshed(["shadow-agents", "findings", "o", "one", "f2"])).toBe(true);
    expect(refreshed(["shadow-agents", "findings", "o", "one", "f1"])).toBe(false);
    expect(pushSnackBar).toHaveBeenCalledWith({
      message: "Agent deleted successfully",
      type: "success",
    });
  });

  it("counts an agent already deleted (404) as deleted, with no error", async () => {
    const { error, refreshed } = await run(status(404));
    expect(error).toBeUndefined();
    expect(refreshed(["shadow-agents", "findings", "o", { management: "unmanaged" }])).toBe(true);
    expect(refreshed(["shadow-agents", "findings", "o", "one", "f1"])).toBe(false);
    expect(pushSnackBar).not.toHaveBeenCalledWith(expect.objectContaining({ type: "error" }));
  });

  it("reports any other failure and refreshes the agent's page too", async () => {
    const { error, refreshed } = await run(status(500));
    expect(error).toMatchObject({ status: 500 });
    expect(refreshed(["shadow-agents", "findings", "o", "one", "f1"])).toBe(true);
    expect(pushSnackBar).toHaveBeenCalledWith(expect.objectContaining({ type: "error" }));
  });
});

describe("useShadowScanDirectUploadEnabled", () => {
  it.each([
    [{ shadowScanDirectUploadEnabled: true }, true],
    [{ shadowScanDirectUploadEnabled: false }, false],
    [{}, false],
  ])("reads %j from the runtime config as %s", async (config, enabled) => {
    getRuntimeConfig.mockResolvedValue(config);
    const hook = await renderHook(() => ({ enabled: useShadowScanDirectUploadEnabled() }));
    await waitFor(() => hook.client.getQueryData(["runtime-config"]) !== undefined);
    await hook.rerender();
    expect(hook.result.current.enabled).toBe(enabled);
    hook.unmount();
  });

  it("is off when the config cannot be read", async () => {
    getRuntimeConfig.mockRejectedValue(new Error("down"));
    const hook = await renderHook(() => ({ enabled: useShadowScanDirectUploadEnabled() }));
    await waitFor(() => hook.client.getQueryState(["runtime-config"])?.status === "error");
    expect(hook.result.current.enabled).toBe(false);
    hook.unmount();
  });
});
