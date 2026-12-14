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

package models

import (
	"time"

	"github.com/google/uuid"
)

// Shadow Agent Discovery platforms (the API calls them providers). The agent
// platforms are scanned through their agent listing APIs.
const (
	ShadowProviderOpenAI    = "openai"
	ShadowProviderAnthropic = "anthropic"
	ShadowProviderBedrock   = "bedrock"
	ShadowProviderGoogle    = "google"
	ShadowProviderFoundry   = "foundry"
	// ShadowProviderCustom is the customer's own agent inventory (Bring your
	// own inventory): files in the Agent Manager format the customer uploads.
	// Its connections hold no credential and no cloud scan reads them.
	ShadowProviderCustom = "custom"
	// Source repository hosts (Method 2). Their connections hold no
	// credential: the source code scan runs on the customer's machine and asks
	// for the Git token there.
	ShadowProviderGitHub = "github"
)

// ShadowProviders lists every supported platform, in display order.
var ShadowProviders = []string{
	ShadowProviderOpenAI, ShadowProviderAnthropic,
	ShadowProviderBedrock, ShadowProviderGoogle, ShadowProviderFoundry, ShadowProviderCustom,
	ShadowProviderGitHub,
}

// Finding kinds: what an agent is at its platform.
const (
	// ShadowKindPlatformAgent is an agent object the platform lists (OpenAI
	// agent, Anthropic Managed Agent, Bedrock classic agent or Agent Registry
	// agent record, Foundry agent, Google Agent Registry agent).
	ShadowKindPlatformAgent = "platform_agent"
	// ShadowKindRuntime is an AgentCore runtime or a Google Agent Runtime
	// engine (reasoning engine).
	ShadowKindRuntime = "runtime"
	// ShadowKindCodeAgent is an agent found in a repository's source code by
	// the source code scan.
	ShadowKindCodeAgent = "code_agent"
)

// Scan statuses. A pending scan is a source code scan waiting for its scan
// command to publish results: the worker never claims it, and it does not
// count as the org's active scan.
const (
	ShadowScanPending   = "pending"
	ShadowScanQueued    = "queued"
	ShadowScanRunning   = "running"
	ShadowScanSucceeded = "succeeded"
	ShadowScanPartial   = "partial"
	ShadowScanFailed    = "failed"
)

// Why a pending scan ended with no results, as shadow_scans.end_reason stores
// it. Queries filter on it, so it is a column rather than a message inside
// the results JSON. A scan that ended any other way has none.
const (
	ShadowScanEndExpired    = "expired"
	ShadowScanEndCancelled  = "cancelled"
	ShadowScanEndSuperseded = "superseded"
)

// ShadowScanExpiredMessage is the result of a pending scan that an earlier
// version failed because its scan command did not publish results within an
// hour. Pending scans no longer expire; scans failed so keep the message.
const ShadowScanExpiredMessage = "expired: no results within 1 hour"

// ShadowScanCancelledMessage is the result of a pending scan the user
// cancelled before any results were published or uploaded.
const ShadowScanCancelledMessage = "cancelled: no results uploaded"

// ShadowScanSupersededMessage is the result of a pending scan that a newer
// scan of the same connection made out of date by publishing its results:
// its own results would be refused.
const ShadowScanSupersededMessage = "superseded: a newer scan published results"

// ShadowScanPlatformDeletedMessage is the result of a pending scan whose
// connection was deleted before any results were published or uploaded.
const ShadowScanPlatformDeletedMessage = "platform deleted: no results uploaded"

// ShadowScanEndedWithoutResults reports whether message is the result of a
// pending scan that ended with no results: it expired, was cancelled, was
// superseded, or its connection was deleted.
func ShadowScanEndedWithoutResults(message string) bool {
	switch message {
	case ShadowScanExpiredMessage, ShadowScanCancelledMessage, ShadowScanSupersededMessage,
		ShadowScanPlatformDeletedMessage:
		return true
	}
	return false
}

// ShadowConnectionCancelledMessage is the result of a connection of a queued
// or running cloud scan the user cancelled before the connection finished.
const ShadowConnectionCancelledMessage = "cancelled"

// Outcomes of a connection while its cloud scan runs.
const (
	ShadowConnectionQueued  = "queued"
	ShadowConnectionRunning = "running"
)

// Outcomes of one provider call (or one connection) within a scan.
const (
	ShadowCallOK               = "ok"
	ShadowCallSkipped          = "skipped"
	ShadowCallAuthFailed       = "auth_failed"
	ShadowCallPermissionDenied = "permission_denied"
	ShadowCallNotFound         = "not_found"
	ShadowCallRateLimited      = "rate_limited"
	ShadowCallUnsupported      = "unsupported_response"
	ShadowCallFailed           = "failed"
)

// ShadowConnection is one platform account an org scans: where to reach the
// platform and, for an AI platform, the credential. The credential is a row
// in secrets (SecretID) and is never returned by the API.
type ShadowConnection struct {
	ID    uuid.UUID `gorm:"column:id;primaryKey"`
	OrgID uuid.UUID `gorm:"column:org_id"`
	Name  string    `gorm:"column:name"`
	// NameKey is the lowercased name: names are unique per org whatever their
	// case.
	NameKey  string                 `gorm:"column:name_key"`
	Provider string                 `gorm:"column:provider"`
	Config   ShadowConnectionConfig `gorm:"column:config;serializer:json"`
	// SecretID is the secrets row holding the encrypted JSON of
	// ShadowConnectionSecret. It is nil for a source host (GitHub) and an
	// uploaded inventory (custom), which store no secret.
	SecretID *uuid.UUID `gorm:"column:secret_id"`
	// Secret is the JSON of ShadowConnectionSecret to store when the
	// connection is created or updated; empty stores none. It is write-only:
	// reading a connection leaves it empty, and the repository's
	// ConnectionSecret reads the stored value.
	Secret string `gorm:"-" json:"-"`
	// SecretHints are redacted hints of the stored secrets ("sk-a...wxyz"),
	// so the UI can say which credential is stored without revealing it.
	SecretHints    map[string]string         `gorm:"column:secret_hints;serializer:json"`
	LastTestedAt   *time.Time                `gorm:"column:last_tested_at"`
	LastTestResult *ShadowConnectionTestInfo `gorm:"column:last_test_result;serializer:json"`
	CreatedBy      *string                   `gorm:"column:created_by"`
	CreatedAt      time.Time                 `gorm:"column:created_at"`
	UpdatedAt      time.Time                 `gorm:"column:updated_at"`
	// LastUploadAt is when a Bring your own inventory file was last saved
	// for the connection; nil for other connections and before the first.
	LastUploadAt *time.Time `gorm:"column:last_upload_at"`
}

func (ShadowConnection) TableName() string { return "shadow_connections" }

// ShadowConnectionConfig is a connection's non-secret settings. Fields apply
// to the providers named in their comment; others leave them empty.
type ShadowConnectionConfig struct {
	// Endpoints holds the base URL of every provider endpoint the connector
	// calls, keyed by endpoint name. Values may contain placeholders such as
	// {region}, {location} or {account}; the user sees the official values
	// prefilled and may change them.
	Endpoints map[string]string `json:"endpoints"`

	// Foundry: the Entra app and the subscriptions to scan.
	TenantID         string   `json:"tenantId,omitempty"`
	ClientID         string   `json:"clientId,omitempty"`
	AllSubscriptions bool     `json:"allSubscriptions,omitempty"`
	SubscriptionIDs  []string `json:"subscriptionIds,omitempty"`
	// Foundry: also list classic (assistants-style) agents.
	IncludeClassicAgents bool `json:"includeClassicAgents,omitempty"`

	// Bedrock: regions, the role to assume and the access key that assumes it.
	Regions     []string `json:"regions,omitempty"`
	RoleARN     string   `json:"roleArn,omitempty"`
	ExternalID  string   `json:"externalId,omitempty"`
	AccessKeyID string   `json:"accessKeyId,omitempty"`

	// Google: projects and locations to scan.
	ProjectIDs []string `json:"projectIds,omitempty"`
	Locations  []string `json:"locations,omitempty"`
	// AllLocations lists each project's Agent Runtime and Agent Registry
	// locations instead of using Locations.
	AllLocations bool `json:"allLocations,omitempty"`
	// IncludeGlobalAndMultiRegion adds the "global" Agent Registry location
	// and the us/eu multi-region Agent Runtime locations.
	IncludeGlobalAndMultiRegion bool `json:"includeGlobalAndMultiRegion,omitempty"`

	// OpenAI project IDs / Anthropic workspace IDs that have a scoped key in
	// the secret (the keys themselves are in the secret).
	ScopedKeyIDs []string `json:"scopedKeyIds,omitempty"`

	// GitHub: the organization or user account whose
	// repositories are scanned.
	Organization string `json:"organization,omitempty"`
	// GitHub: every repository of the organization, or only Repositories.
	AllRepositories bool     `json:"allRepositories,omitempty"`
	Repositories    []string `json:"repositories,omitempty"`
	// GitHub: the repositories are private, so the scan command asks for a
	// token when it runs.
	PrivateRepositories bool `json:"privateRepositories,omitempty"`
	// GitHub: also read CI pipeline definitions.
	ReadCIFiles bool `json:"readCiFiles,omitempty"`

	// DisabledServices are the optional services (Bedrock, Google) the user
	// unticked: the scan does not call them. Listing the disabled ones keeps
	// every service on for connections saved before the option existed.
	DisabledServices []string `json:"disabledServices,omitempty"`
}

// ShadowConnectionSecret is the secret part of a connection. It exists in
// plain text only in memory while a connector runs; it is stored encrypted
// in secrets and never returned, logged or audited.
type ShadowConnectionSecret struct {
	// ScopedKeys maps an OpenAI project ID or an Anthropic workspace ID to a
	// read-only key for it: each key lists its project's or workspace's agents.
	ScopedKeys map[string]string `json:"scopedKeys,omitempty"`
	// ClientSecret is the Entra app's client secret (Foundry).
	ClientSecret string `json:"clientSecret,omitempty"`
	// SecretAccessKey and SessionToken complete the AWS access key.
	SecretAccessKey string `json:"secretAccessKey,omitempty"`
	SessionToken    string `json:"sessionToken,omitempty"`
	// ServiceAccountJSON is a Google service account key file.
	ServiceAccountJSON string `json:"serviceAccountJson,omitempty"`
}

// ShadowConnectionTestInfo is the outcome of a connection test: one entry
// per probed capability.
type ShadowConnectionTestInfo struct {
	OK     bool                    `json:"ok"`
	Checks []ShadowConnectionCheck `json:"checks"`
}

// ShadowConnectionCheck is one probed call of a connection test.
type ShadowConnectionCheck struct {
	Name    string `json:"name"`
	Outcome string `json:"outcome"`
	Message string `json:"message,omitempty"`
	// Unlocks names the evidence this call provides, so a failed check says
	// which agents a scan will miss.
	Unlocks []string `json:"unlocks,omitempty"`
}

// ShadowScan is one discovery run over some of an org's connections.
type ShadowScan struct {
	ID     uuid.UUID `gorm:"column:id;primaryKey"`
	OrgID  uuid.UUID `gorm:"column:org_id"`
	Status string    `gorm:"column:status"`
	// ConnectionIDs are the connections the scan covers. They are rows of
	// shadow_scan_connections, which the repository reads and writes with the
	// scan.
	ConnectionIDs []string `gorm:"-"`
	// InventoryUpload marks a scan created by uploading a Bring your own
	// inventory file. It is finished when created, and is never the latest
	// scan of the org.
	InventoryUpload bool                         `gorm:"column:inventory_upload"`
	Options         ShadowScanOptions            `gorm:"column:options;serializer:json"`
	Results         []ShadowScanConnectionResult `gorm:"column:results;serializer:json"`
	FindingsCount   int                          `gorm:"column:findings_count"`
	// EndReason is why a pending scan ended with no results (ShadowScanEnd*);
	// nil for every other scan.
	EndReason    *string    `gorm:"column:end_reason"`
	RequestedBy  *string    `gorm:"column:requested_by"`
	Attempts     int        `gorm:"column:attempts"`
	ClaimedBy    *string    `gorm:"column:claimed_by"`
	ClaimedUntil *time.Time `gorm:"column:claimed_until"`
	StartedAt    *time.Time `gorm:"column:started_at"`
	FinishedAt   *time.Time `gorm:"column:finished_at"`
	// ScanTokenSHA256 is the SHA-256 of the scan token issued for a pending
	// source code scan, so a publish is accepted only with that scan's own
	// token. It is nil for every other scan, and is never sent to a client.
	ScanTokenSHA256 []byte `gorm:"column:scan_token_sha256" json:"-"`
	// PublishBodySHA256 is the SHA-256 of the request body of the scan
	// command's publish that finished the scan, so a repeat of that same
	// publish gets its saved outcome. It is nil for every other scan,
	// including one whose results file was uploaded from the console.
	PublishBodySHA256 []byte    `gorm:"column:publish_body_sha256" json:"-"`
	CreatedAt         time.Time `gorm:"column:created_at"`
	UpdatedAt         time.Time `gorm:"column:updated_at"`
}

func (ShadowScan) TableName() string { return "shadow_scans" }

// ShadowScanConnection is one connection a scan covers.
type ShadowScanConnection struct {
	OrgID        uuid.UUID `gorm:"column:org_id"`
	ScanID       uuid.UUID `gorm:"column:scan_id;primaryKey"`
	ConnectionID uuid.UUID `gorm:"column:connection_id;primaryKey"`
}

func (ShadowScanConnection) TableName() string { return "shadow_scan_connections" }

// ShadowActiveScan is the org's one queued or running scan. Its primary key
// is the org, so a second active scan for the org cannot be saved.
type ShadowActiveScan struct {
	OrgID  uuid.UUID `gorm:"column:org_id;primaryKey"`
	ScanID uuid.UUID `gorm:"column:scan_id"`
}

func (ShadowActiveScan) TableName() string { return "shadow_active_scans" }

// ShadowScanOptions are the choices made in Generate command for a source
// code scan. Cloud scans have none.
type ShadowScanOptions struct {
	// AIReview sends the matches the rules cannot prove to the customer's LLM.
	AIReview bool `json:"aiReview,omitempty"`
	// DirectUpload gave the scan command a scan token to publish its results
	// with. Without it the results file is uploaded from the console.
	DirectUpload bool `json:"directUpload,omitempty"`
}

// ShadowScanConnectionResult is how one connection fared in a scan.
type ShadowScanConnectionResult struct {
	ConnectionID   string                 `json:"connectionId"`
	ConnectionName string                 `json:"connectionName"`
	Provider       string                 `json:"provider"`
	Outcome        string                 `json:"outcome"`
	Message        string                 `json:"message,omitempty"`
	FindingsCount  int                    `json:"findingsCount"`
	Calls          []ShadowScanCallResult `json:"calls"`
	// StartedAt and FinishedAt are when the scan worker started and ended
	// this connection of a cloud scan.
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	// ScannedRepositories and FailedRepositories are the repositories a
	// source code scan command scanned and could not scan. Cloud scans have
	// none.
	ScannedRepositories []string                     `json:"scannedRepositories,omitempty"`
	FailedRepositories  []ShadowScanFailedRepository `json:"failedRepositories,omitempty"`
}

// ShadowScanFailedRepository is a repository a source code scan command
// could not scan, with its scrubbed reason.
type ShadowScanFailedRepository struct {
	Name    string `json:"name"`
	Message string `json:"message"`
}

// ShadowScanCallResult is the outcome of one provider call (all its pages
// and scopes) in a scan. Messages are sanitised: no bodies, no secrets.
type ShadowScanCallResult struct {
	Call    string `json:"call"`
	Outcome string `json:"outcome"`
	Message string `json:"message,omitempty"`
	Items   int    `json:"items"`
}

// ShadowOwnerHint is the minimised personal data kept to say who created an
// agent, only when the platform's agent listing says so: no more than a
// name, an email and a username or principal.
type ShadowOwnerHint struct {
	Name      string     `json:"name,omitempty"`
	Email     string     `json:"email,omitempty"`
	Username  string     `json:"username,omitempty"`
	Type      string     `json:"type,omitempty"`
	Source    string     `json:"source,omitempty"`
	CreatedAt *time.Time `json:"createdAt,omitempty"`
}

// ShadowFindingRelation links a finding to another one that may be the same
// agent.
type ShadowFindingRelation struct {
	FindingID string `json:"findingId"`
	// Relation is "possible_duplicate".
	Relation string `json:"relation"`
	Reason   string `json:"reason,omitempty"`
	// Source is "correlation" for relations found across connections.
	Source string `json:"source,omitempty"`
}

// ShadowFinding is an agent a platform lists, as one connection found it:
// what the platform reports about it. The same agent
// found through two connections is two rows with the same provider, kind
// and external ID; the API shows them as one agent.
type ShadowFinding struct {
	ID                uuid.UUID               `gorm:"column:id;primaryKey"`
	OrgID             uuid.UUID               `gorm:"column:org_id"`
	ConnectionID      uuid.UUID               `gorm:"column:connection_id"`
	Provider          string                  `gorm:"column:provider"`
	Kind              string                  `gorm:"column:kind"`
	ExternalID        string                  `gorm:"column:external_id"`
	DisplayName       string                  `gorm:"column:display_name"`
	Scope             *string                 `gorm:"column:scope"`
	State             *string                 `gorm:"column:state"`
	OwnerHint         ShadowOwnerHint         `gorm:"column:owner_hint;serializer:json"`
	Attributes        map[string]any          `gorm:"column:attributes;serializer:json"`
	Related           []ShadowFindingRelation `gorm:"column:related;serializer:json"`
	ProviderCreatedAt *time.Time              `gorm:"column:provider_created_at"`
	FirstSeenAt       time.Time               `gorm:"column:first_seen_at"`
	LastSeenAt        time.Time               `gorm:"column:last_seen_at"`
	LastScanID        *uuid.UUID              `gorm:"column:last_scan_id"`
	// Present is false once a complete listing of its connection no longer
	// returns the agent: it was deleted at the platform, or is out of the
	// connection's scope now.
	Present bool `gorm:"column:present"`
	// LinkedAgentID is the agent the finding was onboarded as (nil until it is
	// onboarded); OnboardedAt and OnboardedBy say when and by whom. Every
	// connection's finding of the same agent carries the same link.
	LinkedAgentID *uuid.UUID `gorm:"column:linked_agent_id"`
	OnboardedAt   *time.Time `gorm:"column:onboarded_at"`
	OnboardedBy   *string    `gorm:"column:onboarded_by"`
	// HiddenAt is when the onboarded agent was removed from the unmanaged
	// agents list (nil while it is listed), and HiddenBy who removed it.
	// Every connection's finding of the agent carries it, and scans keep it.
	HiddenAt  *time.Time `gorm:"column:hidden_at"`
	HiddenBy  *string    `gorm:"column:hidden_by"`
	CreatedAt time.Time  `gorm:"column:created_at"`
	UpdatedAt time.Time  `gorm:"column:updated_at"`
}

func (ShadowFinding) TableName() string { return "shadow_findings" }

// ShadowFindingSignal is one piece of evidence on a finding: the listing
// that returned the agent, the exact condition, and what was observed
// (flags and short labels only).
type ShadowFindingSignal struct {
	ID        uuid.UUID `gorm:"column:id;primaryKey"`
	OrgID     uuid.UUID `gorm:"column:org_id"`
	FindingID uuid.UUID `gorm:"column:finding_id"`
	Code      string    `gorm:"column:code"`
	Source    string    `gorm:"column:source"`
	// Condition is not stored: it comes from the evidence catalog when the
	// signal is shown.
	Condition  string         `gorm:"-"`
	Observed   map[string]any `gorm:"column:observed;serializer:json"`
	ScanID     *uuid.UUID     `gorm:"column:scan_id"`
	DetectedAt time.Time      `gorm:"column:detected_at"`
}

func (ShadowFindingSignal) TableName() string { return "shadow_finding_signals" }

// ShadowScanFinding records that a scan saw a finding.
type ShadowScanFinding struct {
	OrgID     uuid.UUID `gorm:"column:org_id"`
	ScanID    uuid.UUID `gorm:"column:scan_id;primaryKey"`
	FindingID uuid.UUID `gorm:"column:finding_id;primaryKey"`
}

func (ShadowScanFinding) TableName() string { return "shadow_scan_findings" }
