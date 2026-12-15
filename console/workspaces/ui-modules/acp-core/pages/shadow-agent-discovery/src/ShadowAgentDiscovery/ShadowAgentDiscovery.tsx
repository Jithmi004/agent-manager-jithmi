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

import { useState } from "react";
import { Box, Divider, ListingTable, Stack, Tab, Tabs } from "@wso2/oxygen-ui";
import { Lock } from "@wso2/oxygen-ui-icons-react";
import {
  generatePath,
  Route,
  Routes,
  useLocation,
  useNavigate,
  useParams,
  useResolvedPath,
  useSearchParams,
} from "react-router-dom";
import { PageLayout, returnToState, StateNotice } from "@agent-management-platform/views";
import { absoluteRouteMap } from "@agent-management-platform/types";
import { ConnectionEditor, editConnectionPath } from "./subComponents/ConnectionEditor";
import { ConnectionsTab } from "./subComponents/ConnectionsTab";
import { FindingDetail } from "./subComponents/FindingDetail";
import { FindingsTab } from "./subComponents/FindingsTab";
import { OnboardFinding } from "./subComponents/OnboardFinding";
import { OverviewPanel } from "./subComponents/OverviewPanel";
import { ScanFindings } from "./subComponents/ScanFindings";
import { ScansTab } from "./subComponents/ScansTab";
import { useShadowAccess } from "./useShadowAccess";
import { LoadingBox } from "./shadowUi";

export type ShadowTab = "overview" | "agents" | "platforms" | "scans";
const TABS: ShadowTab[] = ["overview", "agents", "platforms", "scans"];

const PAGE_TITLE = "Shadow Agent Discovery";
const PAGE_DESCRIPTION =
  "Find the agents your organization runs on AI platforms outside Agent Manager: the unmanaged agents.";

function ShadowOverview({ orgName }: { orgName: string | undefined }) {
  const navigate = useNavigate();
  const location = useLocation();
  const [searchParams, setSearchParams] = useSearchParams();
  const requested = searchParams.get("tab") as ShadowTab | null;
  const tab: ShadowTab = requested && TABS.includes(requested) ? requested : "overview";
  // The Agents tab's source filter is in the URL, so the overview's per-source links open it.
  const provider = searchParams.get("provider") ?? "";
  const setTab = (t: ShadowTab) => setSearchParams({ tab: t }, { replace: true });
  const setProvider = (p: string) =>
    setSearchParams(p ? { tab: "agents", provider: p } : { tab: "agents" }, { replace: true });
  const [tabActions, setTabActions] = useState<HTMLElement | null>(null);
  const openAgents = (p?: string) =>
    setSearchParams(p ? { tab: "agents", provider: p } : { tab: "agents" });
  const newConnection = () =>
    navigate(
      generatePath(
        absoluteRouteMap.children.org.children.shadowAgentDiscovery.children.newConnection.path,
        {
          orgId: orgName ?? "",
        },
      ),
      { state: returnToState(location) },
    );

  return (
    <PageLayout
      title={PAGE_TITLE}
      description={PAGE_DESCRIPTION}
      disableIcon
    >
      <ListingTable.Container>
        <Stack spacing={2.5}>
          <Box>
            {/* On a phone the actions go under the tabs, so the tabs keep their width. */}
            <Stack
              direction={{ xs: "column", sm: "row" }}
              alignItems={{ xs: "stretch", sm: "center" }}
              spacing={{ xs: 0, sm: 2 }}
              sx={{ pr: { sm: 2 } }}
            >
              <Tabs
                value={tab}
                onChange={(_, v: ShadowTab) => setTab(v)}
                variant="scrollable"
                allowScrollButtonsMobile
                sx={{ flex: 1, minWidth: 0 }}
              >
                <Tab value="overview" label="Overview" />
                <Tab value="agents" label="Agents" />
                <Tab value="platforms" label="Sources" />
                <Tab value="scans" label="Scans" />
              </Tabs>
              {/* The open tab's actions, in line with the tabs (Overview and Scans fill it). */}
              <Box
                ref={setTabActions}
                sx={{
                  flexShrink: 0,
                  px: { xs: 2, sm: 0 },
                  pb: { xs: 1, sm: 0 },
                  "&:empty": { display: "none" },
                }}
              />
            </Stack>
            <Divider />
          </Box>
          <Box sx={{ px: 2, pb: 2 }}>
            {tab === "overview" && (
              <OverviewPanel
                orgName={orgName}
                onConnect={newConnection}
                onOpenScans={() => setTab("scans")}
                onOpenPlatforms={() => setTab("platforms")}
                onOpenAgents={openAgents}
                actionsSlot={tabActions}
              />
            )}
            {tab === "agents" && (
              <FindingsTab orgName={orgName} provider={provider} onProviderChange={setProvider} />
            )}
            {tab === "scans" && <ScansTab orgName={orgName} actionsSlot={tabActions} />}
            {tab === "platforms" && (
              <ConnectionsTab
                orgName={orgName}
                onAdd={newConnection}
                onEdit={(c) =>
                  navigate(editConnectionPath(orgName ?? "", c.id), {
                    state: returnToState(location),
                  })
                }
              />
            )}
          </Box>
        </Stack>
      </ListingTable.Container>
    </PageLayout>
  );
}

/**
 * Shadow Agent Discovery (org level): overview, the agents found, sources and
 * scans (each with the agents it found), with the source, agent and onboarding
 * pages below it. Mount it on a "/*" route.
 */
export function ShadowAgentDiscovery() {
  const { orgId } = useParams<{ orgId: string }>();
  const listPath = useResolvedPath(".").pathname;
  const access = useShadowAccess();

  if (!access.resolved) {
    return (
      <PageLayout title={PAGE_TITLE} disableIcon>
        <LoadingBox label="Loading Shadow Agent Discovery" />
      </PageLayout>
    );
  }
  if (!access.canRead) {
    return (
      <PageLayout title={PAGE_TITLE} disableIcon>
        <StateNotice
          icon={Lock}
          title="You don't have access to Shadow Agent Discovery"
          description="It holds platform credentials and shows the agents they reach, so it is available to Agent Manager administrators."
        />
      </PageLayout>
    );
  }
  const agentsPath = `${listPath}?tab=agents`;
  return (
    <Routes>
      <Route index element={<ShadowOverview orgName={orgId} />} />
      <Route
        path="scans/:scanId"
        element={<ScanFindings orgName={orgId} listPath={listPath} />}
      />
      <Route
        path="agents/:findingId"
        element={<FindingDetail orgName={orgId} listPath={agentsPath} />}
      />
      {access.canUpdate && (
        <Route
          path="agents/:findingId/onboard"
          element={<OnboardFinding orgName={orgId} listPath={agentsPath} />}
        />
      )}
      {access.canCreate && (
        <Route
          path="platforms/new"
          element={<ConnectionEditor orgName={orgId} listPath={listPath} />}
        />
      )}
      {access.canUpdate && (
        <Route
          path="platforms/:connectionId/edit"
          element={<ConnectionEditor orgName={orgId} listPath={listPath} />}
        />
      )}
    </Routes>
  );
}

export default ShadowAgentDiscovery;
