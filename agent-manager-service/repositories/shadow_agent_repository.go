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

package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/wso2/agent-manager/agent-manager-service/models"
	"github.com/wso2/agent-manager/agent-manager-service/pkg/dberr"
	"github.com/wso2/agent-manager/agent-manager-service/pkg/dbx"
	"github.com/wso2/agent-manager/agent-manager-service/utils"
)

// ShadowCorrelationSource is the signal source of signals derived across
// connections (not from one provider call).
const ShadowCorrelationSource = "correlation"

// shadowConnectionSecretOwner is the owner kind of a connection's secret.
const shadowConnectionSecretOwner = "shadow_connection"

// shadowMaxParams is how many parameters one multi-row insert binds at most:
// SQL Server takes at most 2100 a statement.
const shadowMaxParams = 2000

// The columns of a row of each table written in batches, which sets how many
// rows one insert writes.
const (
	shadowFindingColumns     = 24
	shadowSignalColumns      = 8
	shadowScanFindingColumns = 3
	shadowScanConnColumns    = 3
)

// shadowBatch is how many rows of a table with columns columns one insert
// writes.
func shadowBatch(columns int) int { return shadowMaxParams / columns }

// shadowActiveStatuses are the statuses of a scan that has not ended.
var shadowActiveStatuses = []string{models.ShadowScanPending, models.ShadowScanQueued, models.ShadowScanRunning}

// ShadowFindingInput is one agent of a connection's scan, as persisted.
type ShadowFindingInput struct {
	Finding models.ShadowFinding
	Signals []models.ShadowFindingSignal
}

// ShadowConnectionApply is what one connection's scan found.
type ShadowConnectionApply struct {
	OrgID         uuid.UUID
	ConnectionID  uuid.UUID
	ScanID        uuid.UUID
	ScanStartedAt time.Time
	Findings      []ShadowFindingInput
	// Complete is true when every listing the connection's settings enable
	// succeeded completely. Only then is an agent of the connection that the
	// scan did not return marked as no longer present, and its stale
	// evidence removed.
	Complete bool
	// UnfinishedScopes are the scopes (for a source code scan, the
	// repositories) the scan could not finish; when Complete, their agents
	// and evidence are left as they are. Empty for cloud scans.
	UnfinishedScopes []string
	// Result, when set, is the connection's final result in a running cloud
	// scan, stored at ResultIndex of the scan's results in the same
	// transaction (its FindingsCount set to the agents written). The scan
	// must still be running under Attempt: otherwise nothing is written and
	// ApplyConnectionResult fails with utils.ErrShadowScanNotRunning.
	Result      *models.ShadowScanConnectionResult
	ResultIndex int
	// Attempt is the scan's attempts value when the worker claimed it, used
	// with Result as a fencing token: a worker whose lease another worker
	// took over (which raised attempts) writes nothing.
	Attempt int
}

// ShadowScanPublish is what a source code scan command published for its
// pending scan of one connection.
type ShadowScanPublish struct {
	// Apply is the connection's result; Apply.ScanID is the scan.
	Apply ShadowConnectionApply
	// Status is the scan's final status.
	Status string
	// Result is the connection's result in the scan. Its FindingsCount is set
	// to the number of agents written.
	Result     models.ShadowScanConnectionResult
	FinishedAt time.Time
	// TokenExpiredCreatedBy is, for a publish with a scan token, when a scan
	// created at or before it has outlived its own scan token, so its results
	// may only be uploaded from the console. The zero time (a console upload)
	// limits none.
	TokenExpiredCreatedBy time.Time
	// BodySHA256 is, for a publish with a scan token, the SHA-256 of its
	// request body, stored with the scan so a repeat of the same publish can
	// be told apart from a different one. Nil (a console upload) stores none.
	BodySHA256 []byte
}

// ShadowFindingFilter selects agents.
type ShadowFindingFilter struct {
	Provider string
	// Onboarded keeps only the onboarded agents (true) or only the others
	// (false); nil keeps both.
	Onboarded    *bool
	ConnectionID *uuid.UUID
	// ScanID keeps the agents that scan found, present or not. Without it,
	// only the agents present now are listed.
	ScanID *uuid.UUID
	Search string
	Limit  int
	Offset int
}

// ShadowFindingSource is one connection that found an agent: the agent's
// finding in that connection.
type ShadowFindingSource struct {
	FindingID      string `json:"findingId"`
	ConnectionID   string `json:"connectionId"`
	ConnectionName string `json:"connectionName"`
	Present        bool   `json:"present"`
}

// ShadowFindingRow is one agent: a finding, its connection's name, and
// every connection that found the same agent (same platform, kind and
// external ID).
type ShadowFindingRow struct {
	models.ShadowFinding
	ConnectionName string                `gorm:"column:connection_name"`
	FoundBy        []ShadowFindingSource `gorm:"-"`
	// LinkedProject and LinkedAgent name the agent the finding was onboarded
	// as (empty until it is onboarded), read from LinkedAgentID.
	LinkedProject string `gorm:"-"`
	LinkedAgent   string `gorm:"-"`
}

// ShadowSummary counts an org's agents (each agent once, however many
// connections found it, and only the agents their platforms still list),
// how many of them are onboarded, and the connections.
type ShadowSummary struct {
	Total       int
	ByProvider  map[string]int
	Onboarded   int
	Connections int
}

// ShadowAgentRepository persists Shadow Agent Discovery connections, scans
// and findings. Every method is scoped to an org except the scan worker's
// claim, which works across orgs by design.
//
//go:generate moq -rm -fmt goimports -skip-ensure -pkg repomocks -out repomocks/shadow_agent_repository_mock.go . ShadowAgentRepository:ShadowAgentRepositoryMock
type ShadowAgentRepository interface {
	ListConnections(ctx context.Context, orgID uuid.UUID) ([]models.ShadowConnection, error)
	GetConnection(ctx context.Context, orgID, id uuid.UUID) (*models.ShadowConnection, error)
	// ConnectionSecret reads the stored secret of c: the JSON of
	// models.ShadowConnectionSecret, or empty when c stores none.
	ConnectionSecret(ctx context.Context, c *models.ShadowConnection) (string, error)
	// CreateConnection stores c, with c.Secret in secrets when it is set. It
	// fails with utils.ErrShadowConnectionNameTaken on a duplicate name
	// (whatever its case).
	CreateConnection(ctx context.Context, c *models.ShadowConnection) error
	// UpdateConnection saves c's name, settings and hints, and replaces its
	// stored secret with c.Secret (removing it when c.Secret is empty). It
	// fails with gorm.ErrRecordNotFound when the org has no connection c.ID.
	UpdateConnection(ctx context.Context, c *models.ShadowConnection) error
	// DeleteConnection deletes the org's connection id with its agents,
	// evidence and secret, and fails its pending scans with
	// models.ShadowScanPlatformDeletedMessage in the same transaction. A
	// publish to one of them waiting on the connection then fails with
	// utils.ErrShadowScanNotPending. It returns false when the org has no
	// connection id.
	DeleteConnection(ctx context.Context, orgID, id uuid.UUID) (bool, error)
	SaveConnectionTest(ctx context.Context, orgID, id uuid.UUID, at time.Time, result models.ShadowConnectionTestInfo) error

	// CreateScan fails with utils.ErrShadowScanInProgress while another scan
	// of the org is queued or running.
	CreateScan(ctx context.Context, s *models.ShadowScan) error
	// CreatePendingScan records s, a pending source code scan of one
	// connection, while it holds a lock on that connection, so a delete of
	// the connection either waits and then fails the scan, or ran first. It
	// fails with gorm.ErrRecordNotFound when the org has no such connection.
	CreatePendingScan(ctx context.Context, s *models.ShadowScan) error
	// ListScans returns a page of the org's scans, newest first, and the
	// count of all its scans.
	ListScans(ctx context.Context, orgID uuid.UUID, limit, offset int) ([]models.ShadowScan, int64, error)
	GetScan(ctx context.Context, orgID, id uuid.UUID) (*models.ShadowScan, error)
	// DeleteFinishedScans deletes the org's scans that are not pending, queued
	// or running, and returns how many it deleted. Agents and their evidence
	// are kept; only the scan records and their per-scan lists go.
	DeleteFinishedScans(ctx context.Context, orgID uuid.UUID) (int64, error)
	// DeleteScan deletes the org's scan id like DeleteFinishedScans does. It
	// fails with gorm.ErrRecordNotFound when the org has no scan id, and with
	// utils.ErrShadowScanActive when the scan is pending, queued or running.
	DeleteScan(ctx context.Context, orgID, id uuid.UUID) error
	// CancelPendingScan fails the org's pending scan id: no results were
	// published or uploaded for it. Each connection of the scan gets a failed
	// result saying so. It returns false when the org has no pending scan id.
	CancelPendingScan(ctx context.Context, orgID, id uuid.UUID, now time.Time) (bool, error)
	// CancelActiveScan fails the org's queued or running cloud scan id at
	// once. Connections that finished keep their results and agents (counted
	// in findings_count); each connection still queued or running fails with
	// models.ShadowConnectionCancelledMessage and keeps what it recorded so
	// far. It returns false when the org has no queued or running scan id, and
	// when every connection of a running scan has finished (its worker
	// records it).
	CancelActiveScan(ctx context.Context, orgID, id uuid.UUID, now time.Time) (bool, error)
	// LatestScan returns the org's newest scan that is not pending (a pending
	// source code scan must not hide a cloud scan that is running) and not an
	// inventory file upload (finished when created, it must not hide one
	// either), or gorm.ErrRecordNotFound when it has none.
	LatestScan(ctx context.Context, orgID uuid.UUID) (*models.ShadowScan, error)
	// ClaimDueScans leases queued scans, and running scans whose lease ran
	// out (their worker died), across orgs. Each claim raises the scan's
	// attempts; the worker passes the claimed value as attempt to the calls
	// below, a fencing token, so a worker whose lease ran out and was taken
	// over changes nothing.
	ClaimDueScans(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]models.ShadowScan, error)
	// RenewScanLease extends the lease of scan id. It returns false, and
	// changes nothing, when the scan is no longer running under attempt (it
	// was cancelled, or another worker took it over).
	RenewScanLease(ctx context.Context, id uuid.UUID, attempt int, until time.Time) (bool, error)
	// UpdateScanProgress writes the results of a running scan so far. It
	// returns false, and changes nothing, when the scan is no longer running
	// under attempt (it was cancelled, or another worker took it over).
	UpdateScanProgress(
		ctx context.Context, id uuid.UUID, attempt int, results []models.ShadowScanConnectionResult,
	) (bool, error)
	// ScanRunning reports whether scan id is still running under attempt.
	ScanRunning(ctx context.Context, id uuid.UUID, attempt int) (bool, error)
	// FinishScan records the outcome of a scan running under s.Attempts. It
	// returns false, and changes nothing, when the scan is no longer running
	// under it (it was cancelled, or another worker took it over).
	FinishScan(ctx context.Context, s *models.ShadowScan) (bool, error)

	// ApplyConnectionResult writes one connection's scan in one transaction
	// and returns how many agents it wrote.
	ApplyConnectionResult(ctx context.Context, in ShadowConnectionApply) (int, error)
	// PublishScanResults finishes a pending source code scan with what its
	// scan command found, in one transaction, and returns how many agents it
	// wrote. It locks the connection and the scan, so publishes of one
	// connection run one at a time. It fails with gorm.ErrRecordNotFound when
	// the org has no such scan or connection, utils.ErrShadowScanNotPending
	// when the scan was published, cancelled or expired already, or its
	// connection was deleted,
	// utils.ErrShadowScanTokenExpired for a scan created at or before
	// in.TokenExpiredCreatedBy, and utils.ErrShadowScanSuperseded when a newer
	// scan of the connection has published its results. In the same
	// transaction it fails every older pending scan of the connection with
	// models.ShadowScanSupersededMessage: their publish would be refused.
	PublishScanResults(ctx context.Context, in ShadowScanPublish) (int, error)
	// SaveUploadedScan records scan, a finished scan of one connection whose
	// agents came from an uploaded inventory file, and applies in (its
	// agents) in one transaction. It returns how many agents it wrote, and
	// sets scan's findings counts to it, and the connection's last upload
	// time to scan's finish. It locks the connection, so uploads of one
	// connection run one at a time. It fails with gorm.ErrRecordNotFound
	// when the org has no such connection, and utils.ErrShadowScanSuperseded
	// when a scan of the connection created after this one has finished
	// meanwhile (one that expired or was cancelled does not count).
	SaveUploadedScan(ctx context.Context, scan *models.ShadowScan, in ShadowConnectionApply) (int, error)
	// ListOrgFindings returns the org's present agents (for correlation).
	ListOrgFindings(ctx context.Context, orgID uuid.UUID) ([]models.ShadowFinding, error)
	// ApplyCorrelation replaces the org's cross-connection relations and
	// evidence.
	ApplyCorrelation(ctx context.Context, orgID uuid.UUID, relations map[uuid.UUID][]models.ShadowFindingRelation,
		signals map[uuid.UUID][]models.ShadowFindingSignal) error

	// ListFindings lists agents, one row per agent however many connections
	// found it.
	ListFindings(ctx context.Context, orgID uuid.UUID, f ShadowFindingFilter) ([]ShadowFindingRow, int, error)
	GetFinding(ctx context.Context, orgID, id uuid.UUID) (*ShadowFindingRow, error)
	ListSignals(ctx context.Context, orgID, findingID uuid.UUID) ([]models.ShadowFindingSignal, error)
	// OnboardFinding links the agent (its finding in every connection that
	// found it) to agentID, the external agent registered for it. It fails
	// with utils.ErrShadowAlreadyOnboarded when the agent is already linked,
	// gorm.ErrRecordNotFound when the org has no such finding, and
	// utils.ErrAgentNotFound when the org has no agent agentID.
	OnboardFinding(ctx context.Context, orgID, id, agentID uuid.UUID, by string, at time.Time) error
	// UnlinkAgent removes the onboarding link to agentID, before the agent is
	// deleted: every finding of the org linked to it, on every connection, is
	// unmanaged again. It returns how many rows it changed.
	UnlinkAgent(ctx context.Context, orgID, agentID uuid.UUID) (int64, error)
	// DeleteFinding deletes an agent: every row of it (one per connection
	// that found it) with its evidence and its per-scan links. It returns
	// false when the org has no finding with that ID.
	DeleteFinding(ctx context.Context, orgID, id uuid.UUID) (bool, error)
	// DeleteFindings deletes every agent of the org with its evidence, and
	// returns how many agents it deleted. Connections and scans are kept.
	DeleteFindings(ctx context.Context, orgID uuid.UUID) (int64, error)
	Summary(ctx context.Context, orgID uuid.UUID) (ShadowSummary, error)
}

type shadowAgentRepository struct {
	db      *gorm.DB
	secrets *SecretStore
}

// NewShadowAgentRepository creates a ShadowAgentRepository.
func NewShadowAgentRepository(db *gorm.DB, secrets *SecretStore) ShadowAgentRepository {
	return &shadowAgentRepository{db: db, secrets: secrets}
}

// ---- connections ----

// shadowNameKey is the key that keeps connection names unique per org
// whatever their case: comparisons are case-sensitive on every database.
func shadowNameKey(name string) string { return strings.ToLower(name) }

func (r *shadowAgentRepository) ListConnections(ctx context.Context, orgID uuid.UUID) ([]models.ShadowConnection, error) {
	var out []models.ShadowConnection
	err := r.db.WithContext(ctx).Where("org_id = ?", orgID).Order("name_key, id").Find(&out).Error
	return out, err
}

func (r *shadowAgentRepository) GetConnection(ctx context.Context, orgID, id uuid.UUID) (*models.ShadowConnection, error) {
	var c models.ShadowConnection
	if err := r.db.WithContext(ctx).Where("org_id = ? AND id = ?", orgID, id).Take(&c).Error; err != nil {
		return nil, err
	}
	return &c, nil
}

func (r *shadowAgentRepository) ConnectionSecret(ctx context.Context, c *models.ShadowConnection) (string, error) {
	return r.secrets.Get(r.db.WithContext(ctx), c.SecretID)
}

func (r *shadowAgentRepository) CreateConnection(ctx context.Context, c *models.ShadowConnection) error {
	if c.ID == uuid.Nil {
		c.ID = NewID()
	}
	c.NameKey = shadowNameKey(c.Name)
	if c.SecretHints == nil {
		c.SecretHints = map[string]string{}
	}
	now := dbx.Now()
	c.CreatedAt, c.UpdatedAt = now, now
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The secret first: the connection refers to it.
		secretID, err := r.secrets.Put(tx, c.OrgID.String(), shadowConnectionSecretOwner, c.ID, nil, c.Secret)
		if err != nil {
			return err
		}
		c.SecretID = secretID
		return tx.Create(c).Error
	})
	if dberr.IsDuplicateKey(err) {
		return utils.ErrShadowConnectionNameTaken
	}
	return err
}

func (r *shadowAgentRepository) UpdateConnection(ctx context.Context, c *models.ShadowConnection) error {
	c.NameKey = shadowNameKey(c.Name)
	if c.SecretHints == nil {
		c.SecretHints = map[string]string{}
	}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := dbx.LockRow(tx, "shadow_connections", "name", "org_id = ? AND id = ?", c.OrgID, c.ID); err != nil {
			return err
		}
		var locked models.ShadowConnection
		if err := tx.Where("org_id = ? AND id = ?", c.OrgID, c.ID).Take(&locked).Error; err != nil {
			return err
		}
		// A new secret rewrites the stored one; none removes it, after the
		// connection stops referring to it.
		c.SecretID = nil
		if c.Secret != "" {
			secretID, err := r.secrets.Put(tx, c.OrgID.String(), shadowConnectionSecretOwner, c.ID, locked.SecretID, c.Secret)
			if err != nil {
				return err
			}
			c.SecretID = secretID
		}
		c.UpdatedAt = dbx.Now()
		if err := tx.Model(&models.ShadowConnection{}).Where("org_id = ? AND id = ?", c.OrgID, c.ID).
			Updates(map[string]any{
				"name":         c.Name,
				"name_key":     c.NameKey,
				"config":       dbx.JSON(c.Config),
				"secret_id":    c.SecretID,
				"secret_hints": dbx.JSON(c.SecretHints),
				"updated_at":   c.UpdatedAt,
			}).Error; err != nil {
			return err
		}
		if c.SecretID == nil {
			return ReleaseSecret(tx, locked.SecretID)
		}
		return nil
	})
	if dberr.IsDuplicateKey(err) {
		return utils.ErrShadowConnectionNameTaken
	}
	return err
}

func (r *shadowAgentRepository) DeleteConnection(ctx context.Context, orgID, id uuid.UUID) (bool, error) {
	deleted := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The connection first, as a publish does, so a publish of its
		// pending scan waits and then finds the scan failed (409), and a
		// pending scan being created waits and is then failed too.
		err := dbx.LockRow(tx, "shadow_connections", "name", "org_id = ? AND id = ?", orgID, id)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("locking the connection: %w", err)
		}
		var conn models.ShadowConnection
		if err := tx.Where("org_id = ? AND id = ?", orgID, id).Take(&conn).Error; err != nil {
			return err
		}
		// Scans have no foreign key to their connection, so a pending scan
		// would wait for results forever. It fails while the connection
		// still exists, so its result keeps the connection's name.
		var pending []uuid.UUID
		if err := tx.Model(&models.ShadowScan{}).
			Where("org_id = ? AND status = ? AND id IN (?)", orgID, models.ShadowScanPending,
				shadowScansOfConnection(tx, orgID, id)).
			Pluck("id", &pending).Error; err != nil {
			return fmt.Errorf("listing the pending scans: %w", err)
		}
		if _, err := failPendingScans(tx, orgID, pending, dbx.Now(), models.ShadowScanPlatformDeletedMessage); err != nil {
			return fmt.Errorf("failing the pending scans: %w", err)
		}
		// Its agents, their evidence and their per-scan links go with it
		// (ON DELETE CASCADE).
		res := tx.Where("org_id = ? AND id = ?", orgID, id).Delete(&models.ShadowConnection{})
		if res.Error != nil {
			return res.Error
		}
		deleted = res.RowsAffected > 0
		return ReleaseSecret(tx, conn.SecretID)
	})
	return deleted, err
}

func (r *shadowAgentRepository) SaveConnectionTest(
	ctx context.Context, orgID, id uuid.UUID, at time.Time, result models.ShadowConnectionTestInfo,
) error {
	return r.db.WithContext(ctx).Model(&models.ShadowConnection{}).
		Where("org_id = ? AND id = ?", orgID, id).
		Updates(map[string]any{"last_tested_at": at, "last_test_result": dbx.JSON(result)}).Error
}

// shadowScansOfConnection is a subquery of the ids of the org's scans that
// cover connection connID.
func shadowScansOfConnection(db *gorm.DB, orgID, connID uuid.UUID) *gorm.DB {
	return db.Model(&models.ShadowScanConnection{}).Select("scan_id").
		Where("org_id = ? AND connection_id = ?", orgID, connID)
}

// shadowEndReason is the end_reason of a scan that ended with message: set
// only when it ended with no results, so the newer-scan checks can skip it.
func shadowEndReason(message string) *string {
	switch message {
	case models.ShadowScanExpiredMessage:
		return optional(models.ShadowScanEndExpired)
	case models.ShadowScanCancelledMessage:
		return optional(models.ShadowScanEndCancelled)
	case models.ShadowScanSupersededMessage:
		return optional(models.ShadowScanEndSuperseded)
	}
	return nil
}

// failPendingScans fails the org's scans ids that are still pending: each
// connection of a scan gets a failed result with message and no agents. It
// returns how many scans it failed.
func failPendingScans(tx *gorm.DB, orgID uuid.UUID, ids []uuid.UUID, now time.Time, message string) (int64, error) {
	var failed int64
	for _, id := range ids {
		connIDs, err := shadowScanConnectionIDs(tx, id)
		if err != nil {
			return 0, err
		}
		conns, err := shadowConnectionsByID(tx, orgID, connIDs)
		if err != nil {
			return 0, err
		}
		results := make([]models.ShadowScanConnectionResult, 0, len(connIDs))
		for _, connID := range connIDs {
			c := conns[connID]
			results = append(results, models.ShadowScanConnectionResult{
				ConnectionID: connID, ConnectionName: c.Name, Provider: c.Provider,
				Outcome: models.ShadowScanFailed, Message: message, Calls: []models.ShadowScanCallResult{},
			})
		}
		res := tx.Model(&models.ShadowScan{}).
			Where("org_id = ? AND id = ? AND status = ?", orgID, id, models.ShadowScanPending).
			Updates(map[string]any{
				"status":      models.ShadowScanFailed,
				"results":     dbx.JSON(results),
				"end_reason":  shadowEndReason(message),
				"finished_at": now,
				"updated_at":  now,
			})
		if res.Error != nil {
			return 0, res.Error
		}
		failed += res.RowsAffected
	}
	return failed, nil
}

// shadowConnectionsByID returns the org's connections ids, by id. An id with
// no connection (it was deleted) is left out.
func shadowConnectionsByID(db *gorm.DB, orgID uuid.UUID, ids []string) (map[string]models.ShadowConnection, error) {
	out := make(map[string]models.ShadowConnection, len(ids))
	for _, chunk := range dbx.Chunks(ids) {
		var conns []models.ShadowConnection
		if err := db.Where("org_id = ? AND id IN ?", orgID, chunk).Find(&conns).Error; err != nil {
			return nil, fmt.Errorf("listing the scan's connections: %w", err)
		}
		for _, c := range conns {
			out[c.ID.String()] = c
		}
	}
	return out, nil
}

// ---- scans ----

// shadowScanConnectionIDs returns the connections scan id covers, in id order.
func shadowScanConnectionIDs(db *gorm.DB, id uuid.UUID) ([]string, error) {
	var ids []uuid.UUID
	if err := db.Model(&models.ShadowScanConnection{}).Where("scan_id = ?", id).
		Pluck("connection_id", &ids).Error; err != nil {
		return nil, fmt.Errorf("listing the scan's connections: %w", err)
	}
	out := make([]string, len(ids))
	for i, c := range ids {
		out[i] = c.String()
	}
	sort.Strings(out)
	return out, nil
}

// loadShadowScanConnections fills the ConnectionIDs of scans.
func loadShadowScanConnections(db *gorm.DB, scans []models.ShadowScan) error {
	for i := range scans {
		ids, err := shadowScanConnectionIDs(db, scans[i].ID)
		if err != nil {
			return err
		}
		scans[i].ConnectionIDs = ids
	}
	return nil
}

// createShadowScan inserts s and the connections it covers, in tx. It sets
// the id, times and empty results the caller left unset, and puts
// s.ConnectionIDs in id order, the order every read returns them in.
func createShadowScan(tx *gorm.DB, s *models.ShadowScan) error {
	if s.ID == uuid.Nil {
		s.ID = NewID()
	}
	if s.CreatedAt.IsZero() {
		s.CreatedAt = dbx.Now()
	}
	if s.UpdatedAt.IsZero() {
		s.UpdatedAt = s.CreatedAt
	}
	if s.Results == nil {
		s.Results = []models.ShadowScanConnectionResult{}
	}
	rows := make([]models.ShadowScanConnection, 0, len(s.ConnectionIDs))
	for _, raw := range s.ConnectionIDs {
		connID, err := uuid.Parse(raw)
		if err != nil {
			return fmt.Errorf("the scan's connection ID %q: %w", raw, err)
		}
		rows = append(rows, models.ShadowScanConnection{OrgID: s.OrgID, ScanID: s.ID, ConnectionID: connID})
	}
	sort.Strings(s.ConnectionIDs)
	if err := tx.Create(s).Error; err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	return tx.CreateInBatches(rows, shadowBatch(shadowScanConnColumns)).Error
}

func (r *shadowAgentRepository) CreateScan(ctx context.Context, s *models.ShadowScan) error {
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := createShadowScan(tx, s); err != nil {
			return err
		}
		if s.Status != models.ShadowScanQueued && s.Status != models.ShadowScanRunning {
			return nil
		}
		// The org's one active scan: a second insert for the org fails.
		return tx.Create(&models.ShadowActiveScan{OrgID: s.OrgID, ScanID: s.ID}).Error
	})
	if dberr.IsDuplicateKey(err) {
		return utils.ErrShadowScanInProgress
	}
	return err
}

func (r *shadowAgentRepository) CreatePendingScan(ctx context.Context, s *models.ShadowScan) error {
	if len(s.ConnectionIDs) != 1 {
		return fmt.Errorf("a pending scan has one connection, not %d", len(s.ConnectionIDs))
	}
	connID, err := uuid.Parse(s.ConnectionIDs[0])
	if err != nil {
		return fmt.Errorf("the scan's connection ID: %w", err)
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := dbx.LockRow(tx, "shadow_connections", "name", "org_id = ? AND id = ?", s.OrgID, connID); err != nil {
			return err
		}
		return createShadowScan(tx, s)
	})
}

func (r *shadowAgentRepository) ListScans(
	ctx context.Context, orgID uuid.UUID, limit, offset int,
) ([]models.ShadowScan, int64, error) {
	db := r.db.WithContext(ctx)
	var total int64
	if err := db.Model(&models.ShadowScan{}).Where("org_id = ?", orgID).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []models.ShadowScan
	// The id breaks ties so pages do not overlap.
	if err := db.Where("org_id = ?", orgID).Order("created_at DESC, id DESC").
		Limit(limit).Offset(offset).Find(&out).Error; err != nil {
		return nil, 0, err
	}
	return out, total, loadShadowScanConnections(db, out)
}

func (r *shadowAgentRepository) GetScan(ctx context.Context, orgID, id uuid.UUID) (*models.ShadowScan, error) {
	db := r.db.WithContext(ctx)
	var s models.ShadowScan
	if err := db.Where("org_id = ? AND id = ?", orgID, id).Take(&s).Error; err != nil {
		return nil, err
	}
	scans := []models.ShadowScan{s}
	if err := loadShadowScanConnections(db, scans); err != nil {
		return nil, err
	}
	return &scans[0], nil
}

// deleteShadowScans deletes the org's finished scans ids, which the caller
// locked. Agents and their evidence are kept.
func deleteShadowScans(tx *gorm.DB, orgID uuid.UUID, ids []uuid.UUID) (int64, error) {
	var deleted int64
	for _, chunk := range dbx.Chunks(ids) {
		// last_scan_id and a signal's scan_id have no foreign key: clear them
		// so nothing points at a deleted scan.
		if err := tx.Model(&models.ShadowFinding{}).Where("org_id = ? AND last_scan_id IN ?", orgID, chunk).
			Update("last_scan_id", nil).Error; err != nil {
			return 0, fmt.Errorf("clearing last scan of findings: %w", err)
		}
		if err := tx.Model(&models.ShadowFindingSignal{}).Where("org_id = ? AND scan_id IN ?", orgID, chunk).
			Update("scan_id", nil).Error; err != nil {
			return 0, fmt.Errorf("clearing scan of signals: %w", err)
		}
		// The per-scan lists: they cascade from their finding, not their
		// scan (one cascade path per table).
		if err := tx.Where("org_id = ? AND scan_id IN ?", orgID, chunk).
			Delete(&models.ShadowScanFinding{}).Error; err != nil {
			return 0, fmt.Errorf("deleting the scans' findings: %w", err)
		}
		// The scans' connections go with them (ON DELETE CASCADE).
		res := tx.Where("org_id = ? AND id IN ? AND status NOT IN ?", orgID, chunk, shadowActiveStatuses).
			Delete(&models.ShadowScan{})
		if res.Error != nil {
			return 0, fmt.Errorf("deleting scans: %w", res.Error)
		}
		deleted += res.RowsAffected
	}
	return deleted, nil
}

func (r *shadowAgentRepository) DeleteFinishedScans(ctx context.Context, orgID uuid.UUID) (int64, error) {
	var deleted int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Lock the finished scans first, as DeleteScan does, so the two never
		// wait on each other's findings.
		if _, err := dbx.LockRows(tx, "shadow_scans", "status", "org_id = ? AND status NOT IN ?",
			orgID, shadowActiveStatuses); err != nil {
			return fmt.Errorf("locking the finished scans: %w", err)
		}
		var ids []uuid.UUID
		if err := tx.Model(&models.ShadowScan{}).Where("org_id = ? AND status NOT IN ?", orgID, shadowActiveStatuses).
			Order("id").Pluck("id", &ids).Error; err != nil {
			return fmt.Errorf("listing the finished scans: %w", err)
		}
		n, err := deleteShadowScans(tx, orgID, ids)
		deleted = n
		return err
	})
	return deleted, err
}

func (r *shadowAgentRepository) DeleteScan(ctx context.Context, orgID, id uuid.UUID) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The row lock orders the delete with a worker or publish that
		// changes the scan's status.
		if err := dbx.LockRow(tx, "shadow_scans", "status", "org_id = ? AND id = ?", orgID, id); err != nil {
			return err
		}
		var scan models.ShadowScan
		if err := tx.Select("status").Where("org_id = ? AND id = ?", orgID, id).Take(&scan).Error; err != nil {
			return err
		}
		switch scan.Status {
		case models.ShadowScanPending, models.ShadowScanQueued, models.ShadowScanRunning:
			return utils.ErrShadowScanActive
		}
		_, err := deleteShadowScans(tx, orgID, []uuid.UUID{id})
		return err
	})
}

func (r *shadowAgentRepository) LatestScan(ctx context.Context, orgID uuid.UUID) (*models.ShadowScan, error) {
	db := r.db.WithContext(ctx)
	var s models.ShadowScan
	if err := db.Where("org_id = ? AND status <> ? AND inventory_upload = ?", orgID, models.ShadowScanPending, false).
		Order("created_at DESC, id DESC").Take(&s).Error; err != nil {
		return nil, err
	}
	scans := []models.ShadowScan{s}
	if err := loadShadowScanConnections(db, scans); err != nil {
		return nil, err
	}
	return &scans[0], nil
}

// shadowScanDue matches a scan a worker can claim: queued, or running with a
// lease that ran out (its worker died).
const shadowScanDue = "(status = ? OR (status = ? AND claimed_until < ?))"

func (r *shadowAgentRepository) ClaimDueScans(
	ctx context.Context, now time.Time, lease time.Duration, limit int,
) ([]models.ShadowScan, error) {
	db := r.db.WithContext(ctx)
	var ids []uuid.UUID
	if err := db.Model(&models.ShadowScan{}).Where(shadowScanDue, models.ShadowScanQueued, models.ShadowScanRunning, now).
		Order("created_at, id").Limit(limit).Pluck("id", &ids).Error; err != nil {
		return nil, fmt.Errorf("finding scans to claim: %w", err)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	// The update checks again that each scan is due, so a scan another
	// worker claimed meanwhile is not claimed twice.
	token := uuid.NewString()
	if err := db.Model(&models.ShadowScan{}).
		Where("id IN ? AND "+shadowScanDue, ids, models.ShadowScanQueued, models.ShadowScanRunning, now).
		Updates(map[string]any{
			"status":        models.ShadowScanRunning,
			"claimed_by":    token,
			"claimed_until": now.Add(lease),
			"attempts":      gorm.Expr("attempts + 1"),
			"updated_at":    now,
		}).Error; err != nil {
		return nil, fmt.Errorf("claiming scans: %w", err)
	}
	// A scan claimed for the first time starts now.
	if err := db.Model(&models.ShadowScan{}).Where("claimed_by = ? AND started_at IS NULL", token).
		Update("started_at", now).Error; err != nil {
		return nil, fmt.Errorf("starting the claimed scans: %w", err)
	}
	var out []models.ShadowScan
	if err := db.Where("claimed_by = ?", token).Order("created_at, id").Find(&out).Error; err != nil {
		return nil, fmt.Errorf("reading the claimed scans: %w", err)
	}
	return out, loadShadowScanConnections(db, out)
}

func (r *shadowAgentRepository) CancelPendingScan(
	ctx context.Context, orgID, id uuid.UUID, now time.Time,
) (bool, error) {
	n, err := failPendingScans(r.db.WithContext(ctx), orgID, []uuid.UUID{id}, now, models.ShadowScanCancelledMessage)
	return n > 0, err
}

// endShadowActiveScan frees the org's active scan slot held by scan id.
func endShadowActiveScan(tx *gorm.DB, orgID, id uuid.UUID) error {
	return tx.Where("org_id = ? AND scan_id = ?", orgID, id).Delete(&models.ShadowActiveScan{}).Error
}

func (r *shadowAgentRepository) CancelActiveScan(
	ctx context.Context, orgID, id uuid.UUID, now time.Time,
) (bool, error) {
	cancelled := false
	active := []string{models.ShadowScanQueued, models.ShadowScanRunning}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The row lock orders the cancel with the worker's claim, progress
		// and finish, which all change only a queued or running scan.
		err := dbx.LockRow(tx, "shadow_scans", "status", "org_id = ? AND id = ? AND status IN ?", orgID, id, active)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("locking the scan: %w", err)
		}
		var scan models.ShadowScan
		if err := tx.Where("org_id = ? AND id = ?", orgID, id).Take(&scan).Error; err != nil {
			return err
		}
		if scan.ConnectionIDs, err = shadowScanConnectionIDs(tx, id); err != nil {
			return err
		}
		byID, err := shadowConnectionsByID(tx, orgID, scan.ConnectionIDs)
		if err != nil {
			return err
		}
		conns := make([]models.ShadowConnection, 0, len(byID))
		for _, c := range byID {
			conns = append(conns, c)
		}
		results, unfinished := FailUnfinishedScanResults(&scan, conns, models.ShadowConnectionCancelledMessage)
		if scan.Status == models.ShadowScanRunning && unfinished == 0 {
			// Every connection has finished: the worker records the scan.
			return nil
		}
		res := tx.Model(&models.ShadowScan{}).Where("org_id = ? AND id = ? AND status IN ?", orgID, id, active).
			Updates(map[string]any{
				"status":         models.ShadowScanFailed,
				"results":        dbx.JSON(results),
				"findings_count": ShadowResultsFindingsCount(results),
				"finished_at":    now,
				"claimed_until":  nil,
				"updated_at":     now,
			})
		if res.Error != nil {
			return fmt.Errorf("cancelling the scan: %w", res.Error)
		}
		cancelled = res.RowsAffected > 0
		return endShadowActiveScan(tx, orgID, id)
	})
	return cancelled, err
}

// ShadowResultsFindingsCount is the number of agents the connections of
// results found.
func ShadowResultsFindingsCount(results []models.ShadowScanConnectionResult) int {
	n := 0
	for _, r := range results {
		n += r.FindingsCount
	}
	return n
}

// FailUnfinishedScanResults returns the results of a scan that stopped
// before it finished (cancelled, or given up): one per connection, in order,
// and how many connections had not finished. A connection that finished
// keeps its result; one still queued or running fails with message and
// keeps the calls it made so far. conns fill in the name and platform of a
// connection that has none yet.
func FailUnfinishedScanResults(
	scan *models.ShadowScan, conns []models.ShadowConnection, message string,
) ([]models.ShadowScanConnectionResult, int) {
	byID := make(map[string]models.ShadowScanConnectionResult, len(scan.Results))
	for _, r := range scan.Results {
		byID[r.ConnectionID] = r
	}
	connByID := make(map[string]models.ShadowConnection, len(conns))
	for _, c := range conns {
		connByID[c.ID.String()] = c
	}
	out := make([]models.ShadowScanConnectionResult, 0, len(scan.ConnectionIDs))
	unfinished := 0
	for _, id := range scan.ConnectionIDs {
		r, ok := byID[id]
		if ok && r.Outcome != models.ShadowConnectionQueued && r.Outcome != models.ShadowConnectionRunning {
			out = append(out, r)
			continue
		}
		unfinished++
		r.ConnectionID = id
		if c, found := connByID[id]; found {
			if r.ConnectionName == "" {
				r.ConnectionName = c.Name
			}
			if r.Provider == "" {
				r.Provider = c.Provider
			}
		}
		r.Outcome, r.Message, r.FindingsCount, r.FinishedAt = models.ShadowScanFailed, message, 0, nil
		if r.Calls == nil {
			r.Calls = []models.ShadowScanCallResult{}
		}
		out = append(out, r)
	}
	return out, unfinished
}

// shadowRunningUnder matches scan id while it runs under attempt.
const shadowRunningUnder = "id = ? AND status = ? AND attempts = ?"

func (r *shadowAgentRepository) RenewScanLease(
	ctx context.Context, id uuid.UUID, attempt int, until time.Time,
) (bool, error) {
	res := r.db.WithContext(ctx).Model(&models.ShadowScan{}).
		Where(shadowRunningUnder, id, models.ShadowScanRunning, attempt).
		Update("claimed_until", until)
	return res.RowsAffected > 0, res.Error
}

func (r *shadowAgentRepository) UpdateScanProgress(
	ctx context.Context, id uuid.UUID, attempt int, results []models.ShadowScanConnectionResult,
) (bool, error) {
	res := r.db.WithContext(ctx).Model(&models.ShadowScan{}).
		Where(shadowRunningUnder, id, models.ShadowScanRunning, attempt).
		Updates(map[string]any{"results": dbx.JSON(results), "updated_at": dbx.Now()})
	return res.RowsAffected > 0, res.Error
}

func (r *shadowAgentRepository) ScanRunning(ctx context.Context, id uuid.UUID, attempt int) (bool, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&models.ShadowScan{}).
		Where(shadowRunningUnder, id, models.ShadowScanRunning, attempt).Count(&n).Error
	return n > 0, err
}

func (r *shadowAgentRepository) FinishScan(ctx context.Context, s *models.ShadowScan) (bool, error) {
	finished := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&models.ShadowScan{}).
			Where("org_id = ? AND "+shadowRunningUnder, s.OrgID, s.ID, models.ShadowScanRunning, s.Attempts).
			Updates(map[string]any{
				"status":         s.Status,
				"results":        dbx.JSON(s.Results),
				"findings_count": s.FindingsCount,
				"finished_at":    s.FinishedAt,
				"claimed_until":  nil,
				"updated_at":     dbx.Now(),
			})
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		finished = true
		return endShadowActiveScan(tx, s.OrgID, s.ID)
	})
	return finished, err
}

// ---- scan results ----

func (r *shadowAgentRepository) ApplyConnectionResult(ctx context.Context, in ShadowConnectionApply) (int, error) {
	rows := prepareShadowApply(&in)
	written := 0
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var scan models.ShadowScan
		if in.Result != nil {
			// The row lock orders this with a cancel or a take-over: after
			// either nothing is written, and a cancel after this sees the
			// final result.
			err := dbx.LockRow(tx, "shadow_scans", "status", "org_id = ? AND "+shadowRunningUnder,
				in.OrgID, in.ScanID, models.ShadowScanRunning, in.Attempt)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return utils.ErrShadowScanNotRunning
			}
			if err != nil {
				return fmt.Errorf("locking the scan: %w", err)
			}
			if err := tx.Where("org_id = ? AND id = ?", in.OrgID, in.ScanID).Take(&scan).Error; err != nil {
				return err
			}
			if scan.ConnectionIDs, err = shadowScanConnectionIDs(tx, in.ScanID); err != nil {
				return err
			}
		}
		n, err := applyConnectionResult(tx, in, rows)
		written = n
		if err != nil || in.Result == nil {
			return err
		}
		results := scanResultsWith(&scan, in.ResultIndex, *in.Result, n)
		if err := tx.Model(&models.ShadowScan{}).Where("org_id = ? AND id = ?", in.OrgID, in.ScanID).
			Updates(map[string]any{"results": dbx.JSON(results), "updated_at": dbx.Now()}).Error; err != nil {
			return fmt.Errorf("recording the connection's result: %w", err)
		}
		return nil
	})
	return written, err
}

// scanResultsWith returns scan's results, one per connection, with result
// (finding n agents) at index i. A connection with no stored result yet is
// queued.
func scanResultsWith(
	scan *models.ShadowScan, i int, result models.ShadowScanConnectionResult, n int,
) []models.ShadowScanConnectionResult {
	byID := make(map[string]models.ShadowScanConnectionResult, len(scan.Results))
	for _, r := range scan.Results {
		byID[r.ConnectionID] = r
	}
	out := make([]models.ShadowScanConnectionResult, len(scan.ConnectionIDs))
	for j, id := range scan.ConnectionIDs {
		r, ok := byID[id]
		if !ok {
			r = models.ShadowScanConnectionResult{
				ConnectionID: id, Outcome: models.ShadowConnectionQueued, Calls: []models.ShadowScanCallResult{},
			}
		}
		out[j] = r
	}
	if i >= 0 && i < len(out) {
		result.FindingsCount = n
		out[i] = result
	}
	return out
}

// shadowApplyRows is a connection's scan ready for applyConnectionResult:
// its agents with duplicates merged.
type shadowApplyRows struct {
	// count is how many agents the scan found, duplicates included.
	count    int
	findings []shadowFindingRow
}

// shadowFindingRow is one agent to write. f and each signal point into the
// ShadowConnectionApply the row was prepared from, so a shift of its times
// after that (afterLatestSighting) is what gets written.
type shadowFindingRow struct {
	f       *models.ShadowFinding
	signals []*models.ShadowFindingSignal
}

// shadowFindingKey is a finding's identity within its connection.
type shadowFindingKey struct{ kind, externalID string }

// shadowAgentKey is an agent's identity across the org's connections.
type shadowAgentKey struct{ provider, kind, externalID string }

// shadowSignalKey is a piece of evidence's identity within its finding.
type shadowSignalKey struct {
	findingID    uuid.UUID
	code, source string
}

// prepareShadowApply merges in's duplicates: an agent listed twice becomes
// one row with the later listing's fields and the evidence of both, and two
// pieces of an agent's evidence with the same code and source become the
// later one: what writing them one after another leaves.
func prepareShadowApply(in *ShadowConnectionApply) shadowApplyRows {
	rows := shadowApplyRows{count: len(in.Findings), findings: make([]shadowFindingRow, 0, len(in.Findings))}
	pos := make(map[shadowFindingKey]int, len(in.Findings))
	for i := range in.Findings {
		fi := &in.Findings[i]
		signals := make([]*models.ShadowFindingSignal, 0, len(fi.Signals))
		for j := range fi.Signals {
			signals = append(signals, &fi.Signals[j])
		}
		key := shadowFindingKey{kind: fi.Finding.Kind, externalID: fi.Finding.ExternalID}
		if k, ok := pos[key]; ok {
			r := &rows.findings[k]
			// The later listing's fields win, except what a second write
			// leaves alone: the provider, and a creation time it lacks.
			merged := fi.Finding
			merged.Provider = r.f.Provider
			if merged.ProviderCreatedAt == nil {
				merged.ProviderCreatedAt = r.f.ProviderCreatedAt
			}
			r.f = &merged
			r.signals = append(r.signals, signals...)
			continue
		}
		pos[key] = len(rows.findings)
		rows.findings = append(rows.findings, shadowFindingRow{f: &fi.Finding, signals: signals})
	}
	for k := range rows.findings {
		rows.findings[k].signals = lastShadowSignals(rows.findings[k].signals)
	}
	return rows
}

// lastShadowSignals keeps the last of the signals with the same code and
// source.
func lastShadowSignals(signals []*models.ShadowFindingSignal) []*models.ShadowFindingSignal {
	type key struct{ code, source string }
	pos := make(map[key]int, len(signals))
	out := signals[:0:0]
	for _, s := range signals {
		k := key{code: s.Code, source: s.Source}
		if i, ok := pos[k]; ok {
			out[i] = s
			continue
		}
		pos[k] = len(out)
		out = append(out, s)
	}
	return out
}

// applyConnectionResult writes one connection's scan in tx, rows being in's
// agents from prepareShadowApply, and returns how many agents it wrote.
func applyConnectionResult(tx *gorm.DB, in ShadowConnectionApply, rows shadowApplyRows) (int, error) {
	// One scan of a connection writes its agents at a time, so an agent read
	// below as new is still new when it is inserted.
	if err := dbx.LockRow(tx, "shadow_connections", "name", "org_id = ? AND id = ?",
		in.OrgID, in.ConnectionID); err != nil {
		return 0, fmt.Errorf("locking the connection: %w", err)
	}
	var scanID *uuid.UUID
	if in.ScanID != uuid.Nil {
		id := in.ScanID
		scanID = &id
	}
	ids, err := writeShadowFindings(tx, in, scanID, rows.findings)
	if err != nil {
		return 0, err
	}
	if err := writeShadowSignals(tx, in.OrgID, scanID, rows.findings, ids); err != nil {
		return 0, err
	}
	if scanID != nil {
		if err := recordShadowScanFindings(tx, in.OrgID, in.ScanID, ids); err != nil {
			return 0, err
		}
	}
	written := rows.count
	if !in.Complete {
		return written, nil
	}
	// Every listing succeeded: an agent this scan did not return is no
	// longer listed by the platform (or no longer in the connection's
	// scope), and evidence this scan did not see again is gone. Agents
	// of a scope the scan could not finish (a repository a source code
	// scan failed on) keep their presence and evidence.
	stale := tx.Model(&models.ShadowFinding{}).Where("org_id = ? AND connection_id = ? AND present = ? AND last_seen_at < ?",
		in.OrgID, in.ConnectionID, true, in.ScanStartedAt)
	if err := shadowOutsideScopes(stale, in.UnfinishedScopes).
		Updates(map[string]any{"present": false, "updated_at": dbx.Now()}).Error; err != nil {
		return 0, fmt.Errorf("marking agents no longer listed: %w", err)
	}
	present := tx.Model(&models.ShadowFinding{}).Select("id").Where("org_id = ? AND connection_id = ? AND present = ?",
		in.OrgID, in.ConnectionID, true)
	if err := tx.Where("org_id = ? AND source <> ? AND detected_at < ? AND finding_id IN (?)",
		in.OrgID, ShadowCorrelationSource, in.ScanStartedAt, shadowOutsideScopes(present, in.UnfinishedScopes)).
		Delete(&models.ShadowFindingSignal{}).Error; err != nil {
		return 0, fmt.Errorf("removing evidence no longer seen: %w", err)
	}
	return written, nil
}

// shadowOutsideScopes keeps the findings of q that are in none of scopes. A
// cloud finding has no scope, so it is never left out.
func shadowOutsideScopes(q *gorm.DB, scopes []string) *gorm.DB {
	for _, chunk := range dbx.Chunks(scopes) {
		q = q.Where("(scope IS NULL OR scope NOT IN ?)", chunk)
	}
	return q
}

// existingShadowFindings returns the ids of the agents of findings the
// connection already has.
func existingShadowFindings(
	tx *gorm.DB, in ShadowConnectionApply, findings []shadowFindingRow,
) (map[shadowFindingKey]uuid.UUID, error) {
	seen := make(map[string]bool, len(findings))
	externalIDs := make([]string, 0, len(findings))
	for _, r := range findings {
		if !seen[r.f.ExternalID] {
			seen[r.f.ExternalID] = true
			externalIDs = append(externalIDs, r.f.ExternalID)
		}
	}
	out := make(map[shadowFindingKey]uuid.UUID, len(findings))
	for _, chunk := range dbx.Chunks(externalIDs) {
		var found []models.ShadowFinding
		if err := tx.Select("id", "kind", "external_id").
			Where("org_id = ? AND connection_id = ? AND external_id IN ?", in.OrgID, in.ConnectionID, chunk).
			Find(&found).Error; err != nil {
			return nil, fmt.Errorf("reading the connection's agents: %w", err)
		}
		for _, f := range found {
			out[shadowFindingKey{kind: f.Kind, externalID: f.ExternalID}] = f.ID
		}
	}
	return out, nil
}

// writeShadowFindings updates the agents of findings the connection has and
// inserts the others, and returns every agent's id.
func writeShadowFindings(
	tx *gorm.DB, in ShadowConnectionApply, scanID *uuid.UUID, findings []shadowFindingRow,
) (map[shadowFindingKey]uuid.UUID, error) {
	ids, err := existingShadowFindings(tx, in, findings)
	if err != nil {
		return nil, err
	}
	var fresh []shadowFindingRow
	for _, r := range findings {
		if _, ok := ids[shadowFindingKey{kind: r.f.Kind, externalID: r.f.ExternalID}]; !ok {
			fresh = append(fresh, r)
		}
	}
	links, err := shadowAgentOnboardings(tx, in.OrgID, fresh)
	if err != nil {
		return nil, fmt.Errorf("reading the agents' onboarding: %w", err)
	}
	seenAt := in.ScanStartedAt
	stamp := dbx.Now()
	inserts := make([]models.ShadowFinding, 0, len(fresh))
	for _, r := range findings {
		f := r.f
		key := shadowFindingKey{kind: f.Kind, externalID: f.ExternalID}
		if id, ok := ids[key]; ok {
			// An agent the connection has: its listing and sighting change,
			// its onboarding and relations stay.
			update := map[string]any{
				"display_name": f.DisplayName,
				"scope":        shadowOptional(f.Scope),
				"state":        shadowOptional(f.State),
				"owner_hint":   dbx.JSON(f.OwnerHint),
				"attributes":   dbx.JSON(nonNilMap(f.Attributes)),
				"last_seen_at": seenAt,
				"last_scan_id": scanID,
				"present":      true,
				"updated_at":   stamp,
			}
			if f.ProviderCreatedAt != nil {
				update["provider_created_at"] = f.ProviderCreatedAt
			}
			if err := tx.Model(&models.ShadowFinding{}).Where("id = ?", id).Updates(update).Error; err != nil {
				return nil, fmt.Errorf("writing findings: %w", err)
			}
			continue
		}
		// A new agent of the connection starts with the onboarding the same
		// agent has through another connection.
		link := links[shadowAgentKey{provider: f.Provider, kind: f.Kind, externalID: f.ExternalID}]
		row := models.ShadowFinding{
			ID: NewID(), OrgID: in.OrgID, ConnectionID: in.ConnectionID,
			Provider: f.Provider, Kind: f.Kind, ExternalID: f.ExternalID, DisplayName: f.DisplayName,
			Scope: shadowOptional(f.Scope), State: shadowOptional(f.State),
			OwnerHint: f.OwnerHint, Attributes: nonNilMap(f.Attributes), Related: []models.ShadowFindingRelation{},
			ProviderCreatedAt: f.ProviderCreatedAt, FirstSeenAt: seenAt, LastSeenAt: seenAt, LastScanID: scanID,
			Present:       true,
			LinkedAgentID: link.LinkedAgentID, OnboardedAt: link.OnboardedAt, OnboardedBy: link.OnboardedBy,
			CreatedAt: stamp, UpdatedAt: stamp,
		}
		ids[key] = row.ID
		inserts = append(inserts, row)
	}
	if len(inserts) > 0 {
		if err := tx.CreateInBatches(inserts, shadowBatch(shadowFindingColumns)).Error; err != nil {
			return nil, fmt.Errorf("writing findings: %w", err)
		}
	}
	return ids, nil
}

// shadowAgentOnboardings returns, for each agent of fresh that is onboarded,
// the onboarding link a new finding of it starts with: the link the same
// agent already has through another connection (the earliest onboarding), so
// an onboarded agent stays onboarded when another connection finds it. A
// finding that exists already keeps its own link.
func shadowAgentOnboardings(
	tx *gorm.DB, orgID uuid.UUID, fresh []shadowFindingRow,
) (map[shadowAgentKey]models.ShadowFinding, error) {
	wanted := make(map[shadowAgentKey]bool, len(fresh))
	externalIDs := make([]string, 0, len(fresh))
	for _, r := range fresh {
		k := shadowAgentKey{provider: r.f.Provider, kind: r.f.Kind, externalID: r.f.ExternalID}
		if !wanted[k] {
			wanted[k] = true
			externalIDs = append(externalIDs, r.f.ExternalID)
		}
	}
	links := make(map[shadowAgentKey]models.ShadowFinding)
	for _, chunk := range dbx.Chunks(externalIDs) {
		var found []models.ShadowFinding
		if err := tx.Select("provider", "kind", "external_id", "linked_agent_id", "onboarded_at", "onboarded_by").
			Where("org_id = ? AND linked_agent_id IS NOT NULL AND external_id IN ?", orgID, chunk).
			Order("onboarded_at, id").Find(&found).Error; err != nil {
			return nil, err
		}
		for _, f := range found {
			k := shadowAgentKey{provider: f.Provider, kind: f.Kind, externalID: f.ExternalID}
			if _, taken := links[k]; wanted[k] && !taken {
				links[k] = f
			}
		}
	}
	return links, nil
}

// writeShadowSignals updates the evidence of findings their agents have and
// inserts the rest, ids being the agents' ids.
func writeShadowSignals(
	tx *gorm.DB, orgID uuid.UUID, scanID *uuid.UUID, findings []shadowFindingRow, ids map[shadowFindingKey]uuid.UUID,
) error {
	findingIDs := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		findingIDs = append(findingIDs, id)
	}
	existing := make(map[shadowSignalKey]uuid.UUID)
	for _, chunk := range dbx.Chunks(findingIDs) {
		var found []models.ShadowFindingSignal
		if err := tx.Select("id", "finding_id", "code", "source").Where("finding_id IN ?", chunk).
			Find(&found).Error; err != nil {
			return fmt.Errorf("reading evidence: %w", err)
		}
		for _, s := range found {
			existing[shadowSignalKey{findingID: s.FindingID, code: s.Code, source: s.Source}] = s.ID
		}
	}
	var inserts []models.ShadowFindingSignal
	for _, r := range findings {
		findingID := ids[shadowFindingKey{kind: r.f.Kind, externalID: r.f.ExternalID}]
		for _, s := range r.signals {
			if id, ok := existing[shadowSignalKey{findingID: findingID, code: s.Code, source: s.Source}]; ok {
				if err := tx.Model(&models.ShadowFindingSignal{}).Where("id = ?", id).Updates(map[string]any{
					"observed": dbx.JSON(nonNilMap(s.Observed)), "scan_id": scanID, "detected_at": s.DetectedAt,
				}).Error; err != nil {
					return fmt.Errorf("writing evidence: %w", err)
				}
				continue
			}
			inserts = append(inserts, models.ShadowFindingSignal{
				ID: NewID(), OrgID: orgID, FindingID: findingID, Code: s.Code, Source: s.Source,
				Observed: nonNilMap(s.Observed), ScanID: scanID, DetectedAt: s.DetectedAt,
			})
		}
	}
	if len(inserts) == 0 {
		return nil
	}
	if err := tx.CreateInBatches(inserts, shadowBatch(shadowSignalColumns)).Error; err != nil {
		return fmt.Errorf("writing evidence: %w", err)
	}
	return nil
}

// recordShadowScanFindings links the agents ids to scan scanID, once each.
func recordShadowScanFindings(tx *gorm.DB, orgID, scanID uuid.UUID, ids map[shadowFindingKey]uuid.UUID) error {
	findingIDs := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		findingIDs = append(findingIDs, id)
	}
	var inserts []models.ShadowScanFinding
	for _, chunk := range dbx.Chunks(findingIDs) {
		var linked []uuid.UUID
		if err := tx.Model(&models.ShadowScanFinding{}).Where("scan_id = ? AND finding_id IN ?", scanID, chunk).
			Pluck("finding_id", &linked).Error; err != nil {
			return fmt.Errorf("reading the scan's findings: %w", err)
		}
		has := make(map[uuid.UUID]bool, len(linked))
		for _, id := range linked {
			has[id] = true
		}
		for _, id := range chunk {
			if !has[id] {
				inserts = append(inserts, models.ShadowScanFinding{OrgID: orgID, ScanID: scanID, FindingID: id})
			}
		}
	}
	if len(inserts) == 0 {
		return nil
	}
	if err := tx.CreateInBatches(inserts, shadowBatch(shadowScanFindingColumns)).Error; err != nil {
		return fmt.Errorf("recording the scan's findings: %w", err)
	}
	return nil
}

// shadowNewerScanFinished reports whether a scan of connection connID other
// than self, created after createdAt, has finished with results. A scan that
// expired, was cancelled or was superseded (its end_reason is set) saved
// nothing, so it does not count.
func shadowNewerScanFinished(tx *gorm.DB, orgID, connID, self uuid.UUID, createdAt time.Time) (bool, error) {
	var n int64
	if err := tx.Model(&models.ShadowScan{}).
		Where("org_id = ? AND id <> ? AND created_at > ? AND finished_at IS NOT NULL AND end_reason IS NULL AND id IN (?)",
			orgID, self, createdAt, shadowScansOfConnection(tx, orgID, connID)).
		Count(&n).Error; err != nil {
		return false, fmt.Errorf("checking for a newer scan: %w", err)
	}
	return n > 0, nil
}

func (r *shadowAgentRepository) PublishScanResults(ctx context.Context, in ShadowScanPublish) (int, error) {
	ap := in.Apply
	rows := prepareShadowApply(&ap)
	result := in.Result
	result.FindingsCount = rows.count
	written := 0
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The connection first: publishes of one connection queue here, so
		// the newer-scan check below sees every publish committed before.
		err := dbx.LockRow(tx, "shadow_connections", "name", "org_id = ? AND id = ?", ap.OrgID, ap.ConnectionID)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// A delete of the connection that committed while this publish
			// waited failed the scan: say so, as a later publish would.
			var scan models.ShadowScan
			if err := tx.Where("org_id = ? AND id = ?", ap.OrgID, ap.ScanID).Take(&scan).Error; err == nil {
				if err := ShadowScanNotPendingError(&scan); err != nil {
					return err
				}
			}
			return gorm.ErrRecordNotFound
		}
		if err != nil {
			return fmt.Errorf("locking the connection: %w", err)
		}
		if err := dbx.LockRow(tx, "shadow_scans", "status", "org_id = ? AND id = ?", ap.OrgID, ap.ScanID); err != nil {
			return err
		}
		var scan models.ShadowScan
		if err := tx.Where("org_id = ? AND id = ?", ap.OrgID, ap.ScanID).Take(&scan).Error; err != nil {
			return err
		}
		if err := ShadowScanNotPendingError(&scan); err != nil {
			return err
		}
		if !in.TokenExpiredCreatedBy.IsZero() && !scan.CreatedAt.After(in.TokenExpiredCreatedBy) {
			return utils.ErrShadowScanTokenExpired
		}
		newer, err := shadowNewerScanFinished(tx, ap.OrgID, ap.ConnectionID, scan.ID, scan.CreatedAt)
		if err != nil {
			return err
		}
		if newer {
			return utils.ErrShadowScanSuperseded
		}
		// This scan is now the newer scan that refuses the publish of every
		// older pending scan of the connection (the check above), so those
		// end here instead of waiting for results forever. Scans are locked
		// before agents, as the scan deletes do.
		var older []uuid.UUID
		if err := tx.Model(&models.ShadowScan{}).
			Where("org_id = ? AND status = ? AND id <> ? AND created_at < ? AND id IN (?)",
				ap.OrgID, models.ShadowScanPending, scan.ID, scan.CreatedAt,
				shadowScansOfConnection(tx, ap.OrgID, ap.ConnectionID)).
			Order("id").Pluck("id", &older).Error; err != nil {
			return fmt.Errorf("listing the older pending scans: %w", err)
		}
		if _, err := failPendingScans(tx, ap.OrgID, older, in.FinishedAt, models.ShadowScanSupersededMessage); err != nil {
			return fmt.Errorf("failing the older pending scans: %w", err)
		}
		n, err := applyConnectionResult(tx, ap, rows)
		if err != nil {
			return err
		}
		written = n
		startedAt := scan.StartedAt
		if startedAt == nil {
			startedAt = &scan.CreatedAt
		}
		return tx.Model(&models.ShadowScan{}).Where("org_id = ? AND id = ?", ap.OrgID, ap.ScanID).
			Updates(map[string]any{
				"status":              in.Status,
				"results":             dbx.JSON([]models.ShadowScanConnectionResult{result}),
				"findings_count":      n,
				"started_at":          startedAt,
				"finished_at":         in.FinishedAt,
				"claimed_until":       nil,
				"updated_at":          dbx.Now(),
				"publish_body_sha256": in.BodySHA256,
			}).Error
	})
	return written, err
}

// afterLatestSighting moves an upload's times just after the latest time
// an agent of its connection was seen. An upload marks as gone the agents
// last seen before it started, so an upload saved in the same microsecond as
// the one before it would leave that upload's agents present.
func afterLatestSighting(tx *gorm.DB, scan *models.ShadowScan, in *ShadowConnectionApply) error {
	var latest []models.ShadowFinding
	if err := tx.Select("last_seen_at").Where("org_id = ? AND connection_id = ?", in.OrgID, in.ConnectionID).
		Order("last_seen_at DESC").Limit(1).Find(&latest).Error; err != nil {
		return fmt.Errorf("reading the latest sighting: %w", err)
	}
	if len(latest) == 0 || in.ScanStartedAt.After(latest[0].LastSeenAt) {
		return nil
	}
	shift := latest[0].LastSeenAt.Sub(in.ScanStartedAt) + time.Microsecond
	moved := func(t *time.Time) *time.Time {
		if t == nil {
			return nil
		}
		m := t.Add(shift)
		return &m
	}
	in.ScanStartedAt = in.ScanStartedAt.Add(shift)
	// Its evidence too, or the removal of evidence detected before the
	// upload started would take it.
	for i := range in.Findings {
		for j := range in.Findings[i].Signals {
			in.Findings[i].Signals[j].DetectedAt = in.Findings[i].Signals[j].DetectedAt.Add(shift)
		}
	}
	scan.CreatedAt = scan.CreatedAt.Add(shift)
	scan.UpdatedAt = scan.UpdatedAt.Add(shift)
	scan.StartedAt, scan.FinishedAt = moved(scan.StartedAt), moved(scan.FinishedAt)
	for i := range scan.Results {
		scan.Results[i].StartedAt = moved(scan.Results[i].StartedAt)
		scan.Results[i].FinishedAt = moved(scan.Results[i].FinishedAt)
	}
	return nil
}

func (r *shadowAgentRepository) SaveUploadedScan(
	ctx context.Context, scan *models.ShadowScan, in ShadowConnectionApply,
) (int, error) {
	// afterLatestSighting shifts times only, which rows reads when written.
	rows := prepareShadowApply(&in)
	written := 0
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The connection first: uploads of one connection queue here, so the
		// newer-scan check below sees every upload committed before.
		if err := dbx.LockRow(tx, "shadow_connections", "name", "org_id = ? AND id = ?",
			in.OrgID, in.ConnectionID); err != nil {
			return err
		}
		newer, err := shadowNewerScanFinished(tx, in.OrgID, in.ConnectionID, scan.ID, scan.CreatedAt)
		if err != nil {
			return err
		}
		if newer {
			return utils.ErrShadowScanSuperseded
		}
		if err := afterLatestSighting(tx, scan, &in); err != nil {
			return err
		}
		if err := createShadowScan(tx, scan); err != nil {
			return fmt.Errorf("recording the scan: %w", err)
		}
		n, err := applyConnectionResult(tx, in, rows)
		if err != nil {
			return err
		}
		written = n
		for i := range scan.Results {
			if scan.Results[i].ConnectionID == in.ConnectionID.String() {
				scan.Results[i].FindingsCount = n
			}
		}
		scan.FindingsCount = n
		if err := tx.Model(&models.ShadowScan{}).Where("org_id = ? AND id = ?", scan.OrgID, scan.ID).
			Updates(map[string]any{"results": dbx.JSON(scan.Results), "findings_count": n}).Error; err != nil {
			return fmt.Errorf("recording the scan's counts: %w", err)
		}
		uploadedAt := scan.CreatedAt
		if scan.FinishedAt != nil {
			uploadedAt = *scan.FinishedAt
		}
		if err := tx.Model(&models.ShadowConnection{}).Where("org_id = ? AND id = ?", in.OrgID, in.ConnectionID).
			Update("last_upload_at", uploadedAt).Error; err != nil {
			return fmt.Errorf("recording the upload time: %w", err)
		}
		return nil
	})
	return written, err
}

// ShadowScanPublished reports whether s is a source code scan that finished
// with published or uploaded results: it is not pending, and it did not end
// without results (expired, cancelled, superseded, or its connection was
// deleted).
func ShadowScanPublished(s *models.ShadowScan) bool {
	if s.Status == models.ShadowScanPending {
		return false
	}
	for _, r := range s.Results {
		if models.ShadowScanEndedWithoutResults(r.Message) {
			return false
		}
	}
	return true
}

// ShadowScanNotPendingError returns nil for a pending scan,
// utils.ErrShadowScanSuperseded for one a newer scan superseded, and
// otherwise utils.ErrShadowScanNotPending saying whether the scan was
// published already, cancelled, or expired waiting for its results.
func ShadowScanNotPendingError(s *models.ShadowScan) error {
	if s.Status == models.ShadowScanPending {
		return nil
	}
	for _, r := range s.Results {
		if r.Message == models.ShadowScanSupersededMessage {
			return utils.ErrShadowScanSuperseded
		}
		if models.ShadowScanEndedWithoutResults(r.Message) {
			return fmt.Errorf("%w: %s", utils.ErrShadowScanNotPending, r.Message)
		}
	}
	return fmt.Errorf("%w: already published", utils.ErrShadowScanNotPending)
}

func (r *shadowAgentRepository) ListOrgFindings(ctx context.Context, orgID uuid.UUID) ([]models.ShadowFinding, error) {
	var out []models.ShadowFinding
	err := r.db.WithContext(ctx).Where("org_id = ? AND present = ?", orgID, true).Find(&out).Error
	return out, err
}

func (r *shadowAgentRepository) ApplyCorrelation(
	ctx context.Context, orgID uuid.UUID, relations map[uuid.UUID][]models.ShadowFindingRelation,
	signals map[uuid.UUID][]models.ShadowFindingSignal,
) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("org_id = ? AND source = ?", orgID, ShadowCorrelationSource).
			Delete(&models.ShadowFindingSignal{}).Error; err != nil {
			return fmt.Errorf("clearing correlation evidence: %w", err)
		}
		for findingID, list := range signals {
			for i := range list {
				s := &list[i]
				s.Source = ShadowCorrelationSource
				row := models.ShadowFindingSignal{
					ID: NewID(), OrgID: orgID, FindingID: findingID, Code: s.Code, Source: s.Source,
					Observed: nonNilMap(s.Observed), DetectedAt: s.DetectedAt,
				}
				// The same code listed twice for an agent keeps the later one.
				if _, err := dbx.Upsert(tx, &row, func(db *gorm.DB) error {
					return db.Model(&models.ShadowFindingSignal{}).
						Where("finding_id = ? AND code = ? AND source = ?", findingID, s.Code, s.Source).
						Updates(map[string]any{"observed": dbx.JSON(row.Observed), "scan_id": nil, "detected_at": s.DetectedAt}).Error
				}); err != nil {
					return fmt.Errorf("writing correlation evidence: %w", err)
				}
			}
		}
		for _, rels := range relations {
			for i := range rels {
				rels[i].Source = ShadowCorrelationSource
			}
		}
		// Relations are JSON, which is never filtered on: read every agent's
		// and write only those that change.
		var current []models.ShadowFinding
		if err := tx.Select("id", "related").Where("org_id = ?", orgID).Find(&current).Error; err != nil {
			return fmt.Errorf("reading relations: %w", err)
		}
		for _, f := range current {
			want := relations[f.ID]
			if want == nil {
				want = []models.ShadowFindingRelation{}
			}
			if sameShadowRelations(f.Related, want) {
				continue
			}
			if err := tx.Model(&models.ShadowFinding{}).Where("id = ?", f.ID).
				Update("related", dbx.JSON(want)).Error; err != nil {
				return fmt.Errorf("writing relations: %w", err)
			}
		}
		return nil
	})
}

// sameShadowRelations reports whether two relation lists are equal; nil and
// empty are.
func sameShadowRelations(a, b []models.ShadowFindingRelation) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(ja) == string(jb)
}

// ---- agents ----

// shadowSameAgent matches every connection's finding of one agent: same
// org, platform, kind and external ID.
const shadowSameAgent = "org_id = ? AND provider = ? AND kind = ? AND external_id = ?"

// shadowFindingAgent reads the agent finding id stands for, or fails with
// gorm.ErrRecordNotFound.
func shadowFindingAgent(db *gorm.DB, orgID, id uuid.UUID) (models.ShadowFinding, error) {
	var f models.ShadowFinding
	err := db.Select("id", "provider", "kind", "external_id", "linked_agent_id").
		Where("org_id = ? AND id = ?", orgID, id).Take(&f).Error
	return f, err
}

// shadowFindingsWithConnection is the org's findings joined to their
// connections, f and c.
func shadowFindingsWithConnection(db *gorm.DB, orgID uuid.UUID) *gorm.DB {
	return db.Table("shadow_findings f").
		Joins("JOIN shadow_connections c ON c.org_id = f.org_id AND c.id = f.connection_id").
		Where("f.org_id = ?", orgID)
}

func (r *shadowAgentRepository) ListFindings(
	ctx context.Context, orgID uuid.UUID, flt ShadowFindingFilter,
) ([]ShadowFindingRow, int, error) {
	db := r.db.WithContext(ctx)
	matching := func() *gorm.DB {
		q := shadowFindingsWithConnection(db, orgID)
		if flt.ScanID != nil {
			q = q.Where("f.id IN (?)", db.Model(&models.ShadowScanFinding{}).Select("finding_id").
				Where("org_id = ? AND scan_id = ?", orgID, *flt.ScanID))
		} else {
			// The agents their platforms still list.
			q = q.Where("f.present = ?", true)
		}
		if flt.Provider != "" {
			q = q.Where("f.provider = ?", flt.Provider)
		}
		if flt.Onboarded != nil {
			if *flt.Onboarded {
				q = q.Where("f.linked_agent_id IS NOT NULL")
			} else {
				q = q.Where("f.linked_agent_id IS NULL")
			}
		}
		if flt.ConnectionID != nil {
			q = q.Where("f.connection_id = ?", *flt.ConnectionID)
		}
		if s := strings.TrimSpace(flt.Search); s != "" {
			like := "%" + escapeLike(strings.ToLower(s)) + "%"
			q = q.Where(`(lower(f.display_name) LIKE ? ESCAPE '\' OR lower(f.external_id) LIKE ? ESCAPE '\'
				OR lower(f.scope) LIKE ? ESCAPE '\')`, like, like, like)
		}
		return q
	}

	var total int64
	agents := matching().Select("f.provider, f.kind, f.external_id").Group("f.provider, f.kind, f.external_id")
	if err := db.Table("(?) g", agents).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	// One row per agent: its finding in the connection that saw it last, so
	// last_seen_at is the agent's latest sighting. Most recently seen first;
	// the name, provider and ID make the order total for paging.
	ranked := matching().Select(`f.*, c.name AS connection_name,
		ROW_NUMBER() OVER (PARTITION BY f.provider, f.kind, f.external_id
			ORDER BY f.present DESC, f.last_seen_at DESC, c.name_key, f.id) AS rn`)
	var rows []ShadowFindingRow
	if err := db.Table("(?) g", ranked).Where("g.rn = ?", 1).
		Order("g.last_seen_at DESC, lower(g.display_name), g.provider, g.external_id").
		Limit(flt.Limit).Offset(flt.Offset).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	if err := fillShadowFoundBy(db, orgID, rows); err != nil {
		return nil, 0, err
	}
	if err := fillShadowLinkedAgents(db, orgID, rows); err != nil {
		return nil, 0, err
	}
	return rows, int(total), nil
}

func (r *shadowAgentRepository) GetFinding(ctx context.Context, orgID, id uuid.UUID) (*ShadowFindingRow, error) {
	db := r.db.WithContext(ctx)
	var row ShadowFindingRow
	if err := shadowFindingsWithConnection(db, orgID).Select("f.*, c.name AS connection_name").
		Where("f.id = ?", id).Take(&row).Error; err != nil {
		return nil, err
	}
	rows := []ShadowFindingRow{row}
	if err := fillShadowFoundBy(db, orgID, rows); err != nil {
		return nil, err
	}
	if err := fillShadowLinkedAgents(db, orgID, rows); err != nil {
		return nil, err
	}
	return &rows[0], nil
}

// fillShadowLinkedAgents sets the project and name of the agent each
// onboarded row is linked to.
func fillShadowLinkedAgents(db *gorm.DB, orgID uuid.UUID, rows []ShadowFindingRow) error {
	seen := map[uuid.UUID]bool{}
	ids := []uuid.UUID{}
	for _, row := range rows {
		if row.LinkedAgentID != nil && !seen[*row.LinkedAgentID] {
			seen[*row.LinkedAgentID] = true
			ids = append(ids, *row.LinkedAgentID)
		}
	}
	type linked struct {
		ID      uuid.UUID `gorm:"column:id"`
		Name    string    `gorm:"column:name"`
		Project string    `gorm:"column:project_name"`
	}
	byID := make(map[uuid.UUID]linked, len(ids))
	for _, chunk := range dbx.Chunks(ids) {
		var found []linked
		if err := db.Table("agents a").Joins("JOIN projects p ON p.org_id = a.org_id AND p.id = a.project_id").
			Select("a.id, a.name, p.name AS project_name").
			Where("a.org_id = ? AND a.id IN ?", orgID, chunk).Find(&found).Error; err != nil {
			return fmt.Errorf("reading the agents the findings are onboarded as: %w", err)
		}
		for _, a := range found {
			byID[a.ID] = a
		}
	}
	for i := range rows {
		if rows[i].LinkedAgentID == nil {
			continue
		}
		a := byID[*rows[i].LinkedAgentID]
		rows[i].LinkedProject, rows[i].LinkedAgent = a.Project, a.Name
	}
	return nil
}

// fillShadowFoundBy sets each row's FoundBy: every connection whose finding
// is the same agent, present or not, whatever the list's filters, in
// connection name order.
func fillShadowFoundBy(db *gorm.DB, orgID uuid.UUID, rows []ShadowFindingRow) error {
	seen := make(map[string]bool, len(rows))
	externalIDs := make([]string, 0, len(rows))
	for _, row := range rows {
		if !seen[row.ExternalID] {
			seen[row.ExternalID] = true
			externalIDs = append(externalIDs, row.ExternalID)
		}
	}
	type source struct {
		ID           uuid.UUID `gorm:"column:id"`
		ConnectionID uuid.UUID `gorm:"column:connection_id"`
		Provider     string    `gorm:"column:provider"`
		Kind         string    `gorm:"column:kind"`
		ExternalID   string    `gorm:"column:external_id"`
		Present      bool      `gorm:"column:present"`
		Name         string    `gorm:"column:connection_name"`
		NameKey      string    `gorm:"column:connection_name_key"`
	}
	byAgent := make(map[shadowAgentKey][]source)
	for _, chunk := range dbx.Chunks(externalIDs) {
		var found []source
		if err := shadowFindingsWithConnection(db, orgID).
			Select(`f.id, f.connection_id, f.provider, f.kind, f.external_id, f.present,
				c.name AS connection_name, c.name_key AS connection_name_key`).
			Where("f.external_id IN ?", chunk).Find(&found).Error; err != nil {
			return fmt.Errorf("reading the connections that found the agents: %w", err)
		}
		for _, s := range found {
			k := shadowAgentKey{provider: s.Provider, kind: s.Kind, externalID: s.ExternalID}
			byAgent[k] = append(byAgent[k], s)
		}
	}
	for i := range rows {
		sources := byAgent[shadowAgentKey{provider: rows[i].Provider, kind: rows[i].Kind, externalID: rows[i].ExternalID}]
		sort.Slice(sources, func(a, b int) bool {
			if sources[a].NameKey != sources[b].NameKey {
				return sources[a].NameKey < sources[b].NameKey
			}
			return sources[a].ID.String() < sources[b].ID.String()
		})
		rows[i].FoundBy = make([]ShadowFindingSource, 0, len(sources))
		for _, s := range sources {
			rows[i].FoundBy = append(rows[i].FoundBy, ShadowFindingSource{
				FindingID: s.ID.String(), ConnectionID: s.ConnectionID.String(), ConnectionName: s.Name, Present: s.Present,
			})
		}
	}
	return nil
}

// ListSignals returns the evidence of the agent a finding stands for, from
// every connection that found it: each code and source once, as last seen.
func (r *shadowAgentRepository) ListSignals(
	ctx context.Context, orgID, findingID uuid.UUID,
) ([]models.ShadowFindingSignal, error) {
	db := r.db.WithContext(ctx)
	agent, err := shadowFindingAgent(db, orgID, findingID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return []models.ShadowFindingSignal{}, nil
	}
	if err != nil {
		return nil, err
	}
	var all []models.ShadowFindingSignal
	if err := db.Where("org_id = ? AND finding_id IN (?)", orgID,
		db.Model(&models.ShadowFinding{}).Select("id").
			Where(shadowSameAgent, orgID, agent.Provider, agent.Kind, agent.ExternalID)).
		Order("detected_at DESC, id").Find(&all).Error; err != nil {
		return nil, err
	}
	type key struct{ code, source string }
	seen := make(map[key]bool, len(all))
	out := make([]models.ShadowFindingSignal, 0, len(all))
	for _, s := range all {
		k := key{code: s.Code, source: s.Source}
		if !seen[k] {
			seen[k] = true
			out = append(out, s)
		}
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Code != out[b].Code {
			return out[a].Code < out[b].Code
		}
		return out[a].Source < out[b].Source
	})
	return out, nil
}

func (r *shadowAgentRepository) OnboardFinding(
	ctx context.Context, orgID, id, agentID uuid.UUID, by string, at time.Time,
) error {
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		agent, err := shadowFindingAgent(tx, orgID, id)
		if err != nil {
			return err
		}
		// Every connection's finding of the agent gets the link, and only an
		// agent that is not onboarded yet is onboarded: lock its findings
		// before checking.
		if _, err := dbx.LockRows(tx, "shadow_findings", "present", shadowSameAgent,
			orgID, agent.Provider, agent.Kind, agent.ExternalID); err != nil {
			return fmt.Errorf("locking the agent's findings: %w", err)
		}
		var linked int64
		if err := tx.Model(&models.ShadowFinding{}).
			Where(shadowSameAgent+" AND linked_agent_id IS NOT NULL", orgID, agent.Provider, agent.Kind, agent.ExternalID).
			Count(&linked).Error; err != nil {
			return err
		}
		if linked > 0 {
			return utils.ErrShadowAlreadyOnboarded
		}
		return tx.Model(&models.ShadowFinding{}).
			Where(shadowSameAgent, orgID, agent.Provider, agent.Kind, agent.ExternalID).
			Updates(map[string]any{
				"linked_agent_id": agentID, "onboarded_at": at, "onboarded_by": optional(by), "updated_at": dbx.Now(),
			}).Error
	})
	if dberr.IsForeignKeyViolation(err) {
		return utils.ErrAgentNotFound
	}
	return err
}

func (r *shadowAgentRepository) UnlinkAgent(ctx context.Context, orgID, agentID uuid.UUID) (int64, error) {
	return unlinkShadowAgent(r.db.WithContext(ctx), orgID, agentID)
}

// unlinkShadowAgent removes the onboarding link of every finding of the org
// linked to agentID. Deleting an agent runs it in the same transaction, since
// the link's foreign key refuses to delete an agent a finding is linked to.
func unlinkShadowAgent(tx *gorm.DB, orgID, agentID uuid.UUID) (int64, error) {
	res := tx.Model(&models.ShadowFinding{}).
		Where("org_id = ? AND linked_agent_id = ?", orgID, agentID).
		Updates(map[string]any{
			"linked_agent_id": nil, "onboarded_at": nil, "onboarded_by": nil, "updated_at": dbx.Now(),
		})
	return res.RowsAffected, res.Error
}

func (r *shadowAgentRepository) DeleteFinding(ctx context.Context, orgID, id uuid.UUID) (bool, error) {
	deleted := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		agent, err := shadowFindingAgent(tx, orgID, id)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		// Evidence and per-scan links go with their rows (ON DELETE CASCADE).
		res := tx.Where(shadowSameAgent, orgID, agent.Provider, agent.Kind, agent.ExternalID).
			Delete(&models.ShadowFinding{})
		deleted = res.RowsAffected > 0
		return res.Error
	})
	return deleted, err
}

func (r *shadowAgentRepository) DeleteFindings(ctx context.Context, orgID uuid.UUID) (int64, error) {
	var agents int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		perAgent := tx.Model(&models.ShadowFinding{}).Select("provider, kind, external_id").
			Where("org_id = ?", orgID).Group("provider, kind, external_id")
		if err := tx.Table("(?) g", perAgent).Count(&agents).Error; err != nil {
			return fmt.Errorf("counting agents: %w", err)
		}
		if err := tx.Where("org_id = ?", orgID).Delete(&models.ShadowFinding{}).Error; err != nil {
			return fmt.Errorf("deleting agents: %w", err)
		}
		return nil
	})
	return agents, err
}

func (r *shadowAgentRepository) Summary(ctx context.Context, orgID uuid.UUID) (ShadowSummary, error) {
	db := r.db.WithContext(ctx)
	sum := ShadowSummary{ByProvider: map[string]int{}}
	// Each agent once, as its most recently seen finding has it.
	var present []models.ShadowFinding
	if err := db.Select("provider", "kind", "external_id", "linked_agent_id").
		Where("org_id = ? AND present = ?", orgID, true).
		Order("last_seen_at DESC, id").Find(&present).Error; err != nil {
		return sum, err
	}
	seen := make(map[shadowAgentKey]bool, len(present))
	for _, f := range present {
		k := shadowAgentKey{provider: f.Provider, kind: f.Kind, externalID: f.ExternalID}
		if seen[k] {
			continue
		}
		seen[k] = true
		sum.Total++
		sum.ByProvider[f.Provider]++
		if f.LinkedAgentID != nil {
			sum.Onboarded++
		}
	}
	var conns int64
	if err := db.Model(&models.ShadowConnection{}).Where("org_id = ?", orgID).Count(&conns).Error; err != nil {
		return sum, err
	}
	sum.Connections = int(conns)
	return sum, nil
}

// ---- helpers ----

func nonNilMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// shadowOptional is s, or nil when s is empty: not set is NULL, never an empty string.
func shadowOptional(s *string) *string {
	if s == nil || *s == "" {
		return nil
	}
	return s
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// IsShadowNotFound reports gorm's not-found error.
func IsShadowNotFound(err error) bool { return errors.Is(err, gorm.ErrRecordNotFound) }
