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

import { useFeatureManagement } from "@agent-management-platform/feature-management";

export interface ShadowAccess {
  /** Whether the user's access is known yet. */
  resolved: boolean;
  /** May see sources (without secrets), scans and the agents found. */
  canRead: boolean;
  /** May add a source, start a scan and upload an inventory file. */
  canCreate: boolean;
  /** May edit or test a source, cancel a scan and onboard a found agent. */
  canUpdate: boolean;
  /** May delete sources, scans and found agents. */
  canDelete: boolean;
}

/**
 * What the caller may do in Shadow Agent Discovery: the shadow_agent read, create,
 * update and delete scopes (Agent Manager Admin only, by default). The service
 * enforces them; the console only hides what would fail.
 */
export function useShadowAccess(): ShadowAccess {
  const { hasAccess, isAccessLoading } = useFeatureManagement();
  return {
    resolved: !isAccessLoading,
    canRead: hasAccess("shadow_agent_read"),
    canCreate: hasAccess("shadow_agent_create"),
    canUpdate: hasAccess("shadow_agent_update"),
    canDelete: hasAccess("shadow_agent_delete"),
  };
}
