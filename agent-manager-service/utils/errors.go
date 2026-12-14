// Copyright (c) 2025, Choreo Labs LLC. (https://choreolabs.com).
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

package utils

import "errors"

var (
	// Resource not found errors
	ErrProjectNotFound             = errors.New("project not found")
	ErrAgentAlreadyExists          = errors.New("agent already exists")
	ErrAgentNotFound               = errors.New("agent not found")
	ErrOrganizationNotFound        = errors.New("organization not found")
	ErrEnvironmentNotFound         = errors.New("environment not found")
	ErrAgentIdentityNotProvisioned = errors.New("agent identity not yet provisioned for this environment")
	// ErrAgentIdentityRetryNotAllowed is returned when a retry is requested for
	// a binding whose current status is not failed. Maps to 409.
	ErrAgentIdentityRetryNotAllowed = errors.New("agent identity binding is not in a failed state and cannot be retried")
	ErrOrganizationAlreadyExists    = errors.New("organization already exists")
	ErrProjectAlreadyExists         = errors.New("project already exists")
	ErrProjectHasAssociatedAgents   = errors.New("project has associated agents")
	ErrEventDestinationNotFound     = errors.New("event destination not found")
	ErrEventDestinationInUse        = errors.New("event destination is used by one or more subscriptions")
	ErrEventDestinationNameTaken    = errors.New("an event destination with this name already exists")
	ErrEventSubscriptionNotFound    = errors.New("event subscription not found")
	ErrImmutableFieldChange         = errors.New("cannot change immutable field")
	ErrLLMProviderTemplateNotFound  = errors.New("LLM provider template not found")
	ErrLLMProviderTemplateExists    = errors.New("an LLM provider template with this handle already exists")
	// ErrLLMProviderTemplateReadOnly: built-in templates ship with the server and cannot be changed, deleted or shadowed.
	ErrLLMProviderTemplateReadOnly = errors.New("built-in LLM provider templates are read-only")
	// ErrLLMProviderTemplateInUse: a template LLM providers use cannot be deleted.
	ErrLLMProviderTemplateInUse = errors.New("the LLM provider template is in use")
	ErrLLMProviderNotFound      = errors.New("LLM provider not found")
	ErrLLMProviderExists        = errors.New("an LLM provider with this handle already exists")
	ErrMCPServerNotFound        = errors.New("MCP server not found")
	ErrMCPServerExists          = errors.New("an MCP server with this handle already exists")
	// The answers of an MCP server probe that are the server's, or the probe limit's, not the caller's input.
	ErrMCPServerUnreachable   = errors.New("MCP server URL is unreachable")
	ErrMCPServerUnauthorized  = errors.New("MCP server unauthorized")
	ErrMCPResponseTooLarge    = errors.New("MCP response body too large")
	ErrTooManyMCPServerProbes = errors.New("too many MCP server probes in progress")

	// ErrResourceBeingDeleted is returned when a create collides with a same-named
	// resource that has been deleted but is still waiting on its cleanup finalizer.
	// It deliberately does not wrap ErrConflict: callers that recover from a conflict
	// by updating the existing object must not do so against one that is going away.
	ErrResourceBeingDeleted = errors.New("a resource with this name is still being deleted")

	ErrInvalidAdapterType   = errors.New("invalid adapter type")
	ErrGatewayUnreachable   = errors.New("gateway unreachable")
	ErrInvalidGatewayConfig = errors.New("invalid gateway configuration")

	// ErrEnvironmentHasNoGateway is returned when an API agent would be created, built, deployed or
	// promoted into an environment with no ingress gateway. Maps to 409.
	ErrEnvironmentHasNoGateway = errors.New("environment has no ingress gateway")

	// LLM Provider-related errors
	ErrProviderNotFound       = errors.New("provider not found")
	ErrProviderAlreadyExists  = errors.New("provider already exists")
	ErrProviderHasDeployments = errors.New("provider has active deployments")
	ErrDeploymentFailed       = errors.New("deployment failed")
	ErrPolicyNotSupported     = errors.New("policy not supported by gateway")
	ErrInvalidProviderConfig  = errors.New("invalid provider configuration")

	// API Platform integration errors
	ErrHandleExists             = errors.New("handle already exists")
	ErrGatewayHasAssociatedAPIs = errors.New("gateway has associated APIs")
	ErrDevPortalNotFound        = errors.New("devportal not found")
	ErrAPIAlreadyPublished      = errors.New("api is already published to devportal")
	ErrAPIPublicationNotFound   = errors.New("api publication not found")

	// ErrOrphanedAgentConfigsExist is returned when an agent is created with the name of a
	// previously deleted agent whose configuration rows survived, because revoking their LLM
	// proxy credentials failed. Configurations are keyed by agent name, so letting the create
	// through would silently hand the new agent the old agent's un-rotated credential. Maps to 409.
	ErrOrphanedAgentConfigsExist = errors.New("configurations from a previously deleted agent with this name have not been fully revoked")

	ErrSecretPathConflict = errors.New("secret path is owned by another system")
)

// Project-scoped MCP proxy errors.
var (
	// ErrMCPProxyCreateNotPermitted means the caller may update project proxies but not
	// create one, and the upsert would have created it (403 on the project routes).
	ErrMCPProxyCreateNotPermitted = errors.New("not permitted to create MCP proxies")
	// ErrMCPUpstreamNotReady means the proxy's source component has no reachable endpoint in the
	// environment yet (409 UPSTREAM_NOT_READY); nothing was stored.
	ErrMCPUpstreamNotReady = errors.New("the source component is not deployed in this environment yet")
	// ErrMCPProxyEnvironmentNotBound means the proxy has no binding in the environment (404).
	ErrMCPProxyEnvironmentNotBound = errors.New("MCP proxy is not bound to this environment")
	// ErrMCPJWTSecurityNotAvailable is the phase-1 refusal of jwt security (400).
	ErrMCPJWTSecurityNotAvailable = errors.New("jwt security is not available yet")
	// ErrMCPAmbiguousGateway means the binding's environment has more than one egress gateway and the
	// request named none (400 AMBIGUOUS_GATEWAY on the project binding routes).
	ErrMCPAmbiguousGateway = errors.New("the environment has more than one egress gateway; specify gatewayId")
)

// Shadow agent discovery errors.
var (
	ErrShadowConnectionNotFound     = errors.New("shadow agent discovery connection not found")
	ErrShadowConnectionNameTaken    = errors.New("a connection with this name already exists")
	ErrShadowScanNotFound           = errors.New("shadow agent discovery scan not found")
	ErrShadowScanInProgress         = errors.New("a scan is already queued or running for this organization")
	ErrShadowNoConnections          = errors.New("no platform connection to scan")
	ErrShadowFindingNotFound        = errors.New("shadow agent finding not found")
	ErrShadowScanCommandUnavailable = errors.New("source code scans are not set up on this server")
	ErrShadowAlreadyOnboarded       = errors.New("the agent is already onboarded")
	ErrShadowNotOnboarded           = errors.New("only an onboarded agent can be removed from the list")
	// ErrShadowScanNotPending is a publish to, or a cancel of, a source code
	// scan that is no longer waiting for results: it was published already,
	// cancelled, or it expired (before pending scans stopped expiring).
	ErrShadowScanNotPending = errors.New("the scan is not waiting for results")
	// ErrShadowScanFinished is a cancel of a scan that has already finished:
	// it succeeded, was partial, or failed.
	ErrShadowScanFinished = errors.New("the scan has already finished")
	// ErrShadowScanActive is a delete of a scan that is pending, queued or
	// running: it must be cancelled first.
	ErrShadowScanActive = errors.New("the scan is still pending, queued or running; cancel it before deleting it")
	// ErrShadowScanNotRunning is a cloud scan's connection result saved after
	// the scan stopped running: the user cancelled it, or another worker took
	// it over.
	ErrShadowScanNotRunning = errors.New("the scan is no longer running")
	// ErrShadowScanTokenExpired is a publish with a scan token to a scan
	// created longer ago than a scan token lives: its own token has expired,
	// so its results file must be uploaded from the console.
	ErrShadowScanTokenExpired = errors.New(
		"the scan token of this scan has expired; upload the results file from the console")
	// ErrShadowScanSuperseded is a publish to a source code scan after a
	// newer scan of the same connection published its results.
	ErrShadowScanSuperseded = errors.New("a newer scan of this platform has already published results")
	// ErrShadowScanTokenNotForScan is a publish with a scan token that was
	// not issued for the scan it publishes to. Maps to 403.
	ErrShadowScanTokenNotForScan = errors.New("the scan token was not issued for this scan")
)
