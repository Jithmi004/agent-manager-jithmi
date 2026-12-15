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

import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.setConfig({ testTimeout: 30000 });

const hoisted = vi.hoisted(() => ({ access: new Set<string>() }));

vi.mock("@agent-management-platform/feature-management", () => ({
  useFeatureAccess: (key: string) => hoisted.access.has(key),
}));

import { shadowAgentDiscoveryPlugin } from "./plugin";

const byId = Object.fromEntries(shadowAgentDiscoveryPlugin.contributions.map((c) => [c.id, c]));

const Activation = () => {
  const nav = byId.nav as unknown as { useActivation: () => boolean };
  return <div>{`active=${nav.useActivation()}`}</div>;
};

beforeEach(() => {
  hoisted.access = new Set();
});

describe("shadowAgentDiscoveryPlugin", () => {
  it("adds an org menu item with no module or lock: it is a core feature", () => {
    expect(byId.nav).toMatchObject({
      type: "nav-item",
      level: "org",
      section: "main",
      label: "Shadow Agent Discovery",
      route: { path: "/org/:orgId/shadow-agent-discovery" },
    });
    expect(byId.nav).not.toHaveProperty("locked");
    expect(shadowAgentDiscoveryPlugin).not.toHaveProperty("requires");
  });

  it("shows the menu item only with the shadow_agent read scope", () => {
    const { unmount } = render(<Activation />);
    expect(screen.getByText("active=false")).toBeInTheDocument();
    unmount();

    hoisted.access = new Set(["shadow_agent_read"]);
    render(<Activation />);
    expect(screen.getByText("active=true")).toBeInTheDocument();
  });

  it("loads the organization page lazily, with its own pages below it", async () => {
    const route = byId.page as unknown as {
      path: string;
      load: () => Promise<{ default: unknown }>;
    };

    expect(route.path).toBe("/org/:orgId/shadow-agent-discovery/*");
    const { ShadowAgentDiscovery } = await import("./ShadowAgentDiscovery/ShadowAgentDiscovery");
    await expect(route.load()).resolves.toEqual({ default: ShadowAgentDiscovery });
  });
});
