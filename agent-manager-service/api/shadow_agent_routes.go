// Copyright (c) 2026, Choreo Labs LLC. (https://choreolabs.com).
//
// Choreo Labs LLC licenses this file to you under the Apache License,
// Version 2.0 (the "License"); you may not use this file except
// in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.

package api

import (
	"net/http"

	"github.com/wso2/agent-manager/agent-manager-service/audit"
	"github.com/wso2/agent-manager/agent-manager-service/controllers"
	"github.com/wso2/agent-manager/agent-manager-service/middleware"
	"github.com/wso2/agent-manager/agent-manager-service/middleware/growthanalytics"
	"github.com/wso2/agent-manager/agent-manager-service/middleware/jwtassertion"
	"github.com/wso2/agent-manager/agent-manager-service/pkg/logger"
	"github.com/wso2/agent-manager/agent-manager-service/rbac"
	"github.com/wso2/agent-manager/agent-manager-service/wiring"
)

// registerShadowAgentRoutes registers shadow agent discovery. It is an org
// admin feature: connections hold platform credentials, and the agents they
// find are the org's unmanaged agents.
func registerShadowAgentRoutes(rr *middleware.RouteRegistrar, controller controllers.ShadowAgentController) {
	const base = "/shadow-agents"
	rr.HandleFuncWithValidationAndAuthz(route("GET", base+"/providers"), rbac.ShadowAgentRead, controller.ListProviders)
	rr.HandleFuncWithValidationAndAuthz(route("GET", base+"/summary"), rbac.ShadowAgentRead, controller.GetSummary)
	rr.HandleFuncWithValidationAndAuthz(route("GET", base+"/inventory/template"), rbac.ShadowAgentRead, controller.GetInventoryTemplate)

	rr.HandleFuncWithValidationAndAuthz(route("GET", base+"/connections"), rbac.ShadowAgentRead, controller.ListConnections)
	rr.HandleFuncWithValidationAndAuthz(route("POST", base+"/connections"), rbac.ShadowAgentCreate, growthanalytics.Track("amp.discovery.manage-shadow-source", actionDims("created-shadow-source"), controller.CreateConnection))
	rr.HandleFuncWithValidationAndAuthz(route("GET", base+"/connections/{connectionId}"), rbac.ShadowAgentRead, controller.GetConnection)
	rr.HandleFuncWithValidationAndAuthz(route("PUT", base+"/connections/{connectionId}"), rbac.ShadowAgentUpdate, growthanalytics.Track("amp.discovery.manage-shadow-source", actionDims("updated-shadow-source"), controller.UpdateConnection))
	rr.HandleFuncWithValidationAndAuthz(route("DELETE", base+"/connections/{connectionId}"), rbac.ShadowAgentDelete, growthanalytics.Track("amp.discovery.manage-shadow-source", actionDims("deleted-shadow-source"), controller.DeleteConnection))
	// Testing a connection saves the result on it, so it is an update.
	rr.HandleFuncWithValidationAndAuthz(route("POST", base+"/connections/{connectionId}/test"), rbac.ShadowAgentUpdate, growthanalytics.Track("amp.discovery.manage-shadow-source", actionDims("tested-shadow-source"), controller.TestConnection))
	// A source code scan command: a pending scan and, with direct upload, its
	// scan token.
	rr.HandleFuncWithValidationAndAuthz(route("POST", base+"/connections/{connectionId}/runner-scans"), rbac.ShadowAgentCreate, growthanalytics.Track("amp.discovery.run-shadow-scan", actionDims("generated-shadow-scan-command"), controller.CreateRunnerScan))
	// An inventory file upload saves its agents as a finished scan.
	rr.HandleFuncWithValidationAndAuthz(route("POST", base+"/connections/{connectionId}/inventory"), rbac.ShadowAgentCreate, growthanalytics.Track("amp.discovery.run-shadow-scan", actionDims("uploaded-shadow-inventory"), controller.UploadInventory))

	rr.HandleFuncWithValidationAndAuthz(route("GET", base+"/scans"), rbac.ShadowAgentRead, controller.ListScans)
	rr.HandleFuncWithValidationAndAuthz(route("POST", base+"/scans"), rbac.ShadowAgentCreate, growthanalytics.Track("amp.discovery.run-shadow-scan", actionDims("started-shadow-scan"), controller.CreateScan))
	rr.HandleFuncWithValidationAndAuthz(route("DELETE", base+"/scans"), rbac.ShadowAgentDelete, growthanalytics.Track("amp.discovery.run-shadow-scan", actionDims("cleared-shadow-scans"), controller.ClearScans))
	rr.HandleFuncWithValidationAndAuthz(route("GET", base+"/scans/{scanId}"), rbac.ShadowAgentRead, controller.GetScan)
	rr.HandleFuncWithValidationAndAuthz(route("DELETE", base+"/scans/{scanId}"), rbac.ShadowAgentDelete, growthanalytics.Track("amp.discovery.run-shadow-scan", actionDims("deleted-shadow-scan"), controller.DeleteScan))
	// A source code scan's results file, uploaded by a signed-in user: the
	// same permission as creating the scan command.
	rr.HandleFuncWithValidationAndAuthz(route("POST", base+"/scans/{scanId}/results"), rbac.ShadowAgentCreate, growthanalytics.Track("amp.discovery.run-shadow-scan", actionDims("uploaded-shadow-scan-results"), controller.UploadScanResults))
	rr.HandleFuncWithValidationAndAuthz(route("POST", base+"/scans/{scanId}/cancel"), rbac.ShadowAgentUpdate, growthanalytics.Track("amp.discovery.run-shadow-scan", actionDims("cancelled-shadow-scan"), controller.CancelScan))

	rr.HandleFuncWithValidationAndAuthz(route("GET", base+"/findings"), rbac.ShadowAgentRead, controller.ListFindings)
	rr.HandleFuncWithValidationAndAuthz(route("DELETE", base+"/findings"), rbac.ShadowAgentDelete, growthanalytics.Track("amp.discovery.manage-shadow-agent", actionDims("deleted-all-shadow-agents"), controller.DeleteFindings))
	rr.HandleFuncWithValidationAndAuthz(route("GET", base+"/findings/{findingId}"), rbac.ShadowAgentRead, controller.GetFinding)
	rr.HandleFuncWithValidationAndAuthz(route("POST", base+"/findings/{findingId}/onboarding"), rbac.ShadowAgentUpdate, growthanalytics.Track("amp.discovery.manage-shadow-agent", actionDims("onboarded-shadow-agent"), controller.OnboardFinding))
	rr.HandleFuncWithValidationAndAuthz(route("DELETE", base+"/findings/{findingId}"), rbac.ShadowAgentDelete, growthanalytics.Track("amp.discovery.manage-shadow-agent", actionDims("deleted-shadow-agent"), controller.DeleteFinding))
}

// registerShadowPublisherRoute registers POST
// /api/v1/shadow-agent-publisher/scans/{scanId}/results, where a source code
// scan command publishes what it found, with its scan token. It is not a
// signed-in route: the scan token is signed by this service, not by the
// identity provider, so ShadowPublisherAuthMiddleware checks it in place of
// the sign-in check, and admits nothing else. The organization comes from the
// token. The service records the publish itself (shadow-scan:publish) and
// refuses it unrecorded.
func registerShadowPublisherRoute(mux *http.ServeMux, params *wiring.AppParams) {
	h := http.Handler(http.HandlerFunc(params.ShadowAgentController.PublishScanResults))
	h = middleware.WithAuditRecorder(params.AuditRecorder, audit.SurfacePublisher)(h)
	h = jwtassertion.ShadowPublisherAuthMiddleware(params.ShadowScanTokens)(h)
	h = logger.RequestLogger()(h)
	h = middleware.AddCorrelationID()(h)
	mux.Handle("POST /api/v1/shadow-agent-publisher/scans/{scanId}/results", middleware.RecovererOnPanic()(h))
}
