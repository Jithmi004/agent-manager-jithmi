//go:build integration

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
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/agent-manager/agent-manager-service/db"
	"github.com/wso2/agent-manager/agent-manager-service/models"
	"github.com/wso2/agent-manager/agent-manager-service/pkg/dbx"
)

// These tests check the shadow agent discovery tables themselves (keys, foreign keys and cascades) on the migrated
// schema, before any repository uses them.

// shadowWorld is one org's connection, scan and finding, with the finding's signal and the scan's sighting of it.
type shadowWorld struct {
	org        uuid.UUID
	connection models.ShadowConnection
	scan       models.ShadowScan
	finding    models.ShadowFinding
	signal     models.ShadowFindingSignal
}

func shadowConnectionRow(org uuid.UUID, name string) models.ShadowConnection {
	now := dbx.Now()
	return models.ShadowConnection{
		ID: uuid.New(), OrgID: org, Name: name, NameKey: strings.ToLower(name), Provider: models.ShadowProviderOpenAI,
		Config:      models.ShadowConnectionConfig{Endpoints: map[string]string{"agents": "https://api.openai.com"}},
		SecretHints: map[string]string{"proj_1": "sk-a...wxyz"}, CreatedAt: now, UpdatedAt: now,
	}
}

// newShadowWorld saves a connection, a succeeded scan of it, one finding with one signal, and the scan's sighting.
func newShadowWorld(t *testing.T) shadowWorld {
	t.Helper()
	gormDB := db.GetDB()
	org := uuid.MustParse(newOrg(t))
	now := dbx.Now()
	w := shadowWorld{org: org, connection: shadowConnectionRow(org, "OpenAI")}
	require.NoError(t, gormDB.Create(&w.connection).Error)

	w.scan = models.ShadowScan{
		ID: uuid.New(), OrgID: org, Status: models.ShadowScanSucceeded,
		Results: []models.ShadowScanConnectionResult{}, CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(t, gormDB.Create(&w.scan).Error)
	require.NoError(t, gormDB.Create(&models.ShadowScanConnection{
		OrgID: org, ScanID: w.scan.ID, ConnectionID: w.connection.ID,
	}).Error)

	w.finding = models.ShadowFinding{
		ID: uuid.New(), OrgID: org, ConnectionID: w.connection.ID, Provider: models.ShadowProviderOpenAI,
		Kind: models.ShadowKindPlatformAgent, ExternalID: "asst_1", DisplayName: "support-bot",
		OwnerHint: models.ShadowOwnerHint{}, Attributes: map[string]any{}, Related: []models.ShadowFindingRelation{},
		FirstSeenAt: now, LastSeenAt: now, LastScanID: &w.scan.ID, Present: true, CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(t, gormDB.Create(&w.finding).Error)
	w.signal = models.ShadowFindingSignal{
		ID: uuid.New(), OrgID: org, FindingID: w.finding.ID, Code: "openai.agent_object", Source: "GET /v1/agents",
		Observed: map[string]any{}, ScanID: &w.scan.ID, DetectedAt: now,
	}
	require.NoError(t, gormDB.Create(&w.signal).Error)
	require.NoError(t, gormDB.Create(&models.ShadowScanFinding{
		OrgID: org, ScanID: w.scan.ID, FindingID: w.finding.ID,
	}).Error)
	return w
}

func countRows(t *testing.T, table, where string, args ...any) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.GetDB().Table(table).Where(where, args...).Count(&n).Error)
	return n
}

func TestShadowRowsRoundTrip(t *testing.T) {
	w := newShadowWorld(t)
	gormDB := db.GetDB()

	var conn models.ShadowConnection
	require.NoError(t, gormDB.Where("org_id = ? AND id = ?", w.org, w.connection.ID).First(&conn).Error)
	assert.Equal(t, "openai", conn.NameKey)
	assert.Equal(t, "https://api.openai.com", conn.Config.Endpoints["agents"])
	assert.Equal(t, "sk-a...wxyz", conn.SecretHints["proj_1"])
	assert.Nil(t, conn.SecretID, "a connection saved without a credential has no secret")
	assert.Nil(t, conn.CreatedBy, "an unknown creator is NULL, not ''")

	var scan models.ShadowScan
	require.NoError(t, gormDB.Where("org_id = ? AND id = ?", w.org, w.scan.ID).First(&scan).Error)
	assert.Equal(t, models.ShadowScanSucceeded, scan.Status)
	assert.False(t, scan.InventoryUpload)
	assert.Nil(t, scan.EndReason)
	assert.True(t, scan.CreatedAt.Equal(w.scan.CreatedAt), "times read back as written")

	var finding models.ShadowFinding
	require.NoError(t, gormDB.Where("org_id = ? AND id = ?", w.org, w.finding.ID).First(&finding).Error)
	assert.Equal(t, "support-bot", finding.DisplayName)
	assert.Nil(t, finding.Scope)
	assert.Nil(t, finding.LinkedAgentID)
	require.NotNil(t, finding.LastScanID)
	assert.Equal(t, w.scan.ID, *finding.LastScanID)
	assert.True(t, finding.Present)

	var signal models.ShadowFindingSignal
	require.NoError(t, gormDB.Where("org_id = ? AND id = ?", w.org, w.signal.ID).First(&signal).Error)
	assert.Equal(t, "openai.agent_object", signal.Code)
}

func TestShadowConnectionSecretMustBeTheOrgs(t *testing.T) {
	gormDB := db.GetDB()
	org := uuid.MustParse(newOrg(t))
	now := dbx.Now()
	secret := models.Secret{
		ID: uuid.New(), OrgID: org.String(), OwnerKind: "shadow_connection", OwnerID: uuid.New(),
		Provider: "local", Ciphertext: []byte{1}, Version: 1, CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(t, gormDB.Create(&secret).Error)

	conn := shadowConnectionRow(org, "Prod OpenAI")
	conn.SecretID = &secret.ID
	require.NoError(t, gormDB.Create(&conn).Error)

	other := shadowConnectionRow(uuid.MustParse(newOrg(t)), "Prod OpenAI")
	other.SecretID = &secret.ID
	require.Error(t, gormDB.Create(&other).Error, "a connection cannot point at another org's secret")
}

func TestShadowConnectionNamesAreUniqueWhateverTheirCase(t *testing.T) {
	gormDB := db.GetDB()
	org := uuid.MustParse(newOrg(t))
	first := shadowConnectionRow(org, "Prod AWS")
	require.NoError(t, gormDB.Create(&first).Error)

	clash := shadowConnectionRow(org, "prod aws")
	inserted, err := dbx.InsertIfAbsent(gormDB, &clash)
	require.NoError(t, err)
	assert.False(t, inserted, "\"prod aws\" clashes with \"Prod AWS\" in the same org")

	elsewhere := shadowConnectionRow(uuid.MustParse(newOrg(t)), "prod aws")
	inserted, err = dbx.InsertIfAbsent(gormDB, &elsewhere)
	require.NoError(t, err)
	assert.True(t, inserted, "another org may use the name")
}

func TestShadowOneActiveScanPerOrg(t *testing.T) {
	w := newShadowWorld(t)
	gormDB := db.GetDB()
	now := dbx.Now()
	second := models.ShadowScan{
		ID: uuid.New(), OrgID: w.org, Status: models.ShadowScanQueued,
		Results: []models.ShadowScanConnectionResult{}, CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(t, gormDB.Create(&second).Error)

	inserted, err := dbx.InsertIfAbsent(gormDB, &models.ShadowActiveScan{OrgID: w.org, ScanID: w.scan.ID})
	require.NoError(t, err)
	require.True(t, inserted)
	inserted, err = dbx.InsertIfAbsent(gormDB, &models.ShadowActiveScan{OrgID: w.org, ScanID: second.ID})
	require.NoError(t, err)
	assert.False(t, inserted, "the org already has an active scan")

	// Deleting the active scan frees the org (its sighting goes first: only the finding cascades there).
	require.NoError(t, gormDB.Where("scan_id = ?", w.scan.ID).Delete(&models.ShadowScanFinding{}).Error)
	require.NoError(t, gormDB.Where("org_id = ? AND id = ?", w.org, w.scan.ID).Delete(&models.ShadowScan{}).Error)
	inserted, err = dbx.InsertIfAbsent(gormDB, &models.ShadowActiveScan{OrgID: w.org, ScanID: second.ID})
	require.NoError(t, err)
	assert.True(t, inserted)
}

func TestShadowDeletingAConnectionCascadesToItsAgents(t *testing.T) {
	w := newShadowWorld(t)
	gormDB := db.GetDB()

	require.NoError(t, gormDB.Where("org_id = ? AND id = ?", w.org, w.connection.ID).
		Delete(&models.ShadowConnection{}).Error)

	assert.Zero(t, countRows(t, "shadow_findings", "id = ?", w.finding.ID))
	assert.Zero(t, countRows(t, "shadow_finding_signals", "id = ?", w.signal.ID))
	assert.Zero(t, countRows(t, "shadow_scan_findings", "finding_id = ?", w.finding.ID))
	assert.EqualValues(t, 1, countRows(t, "shadow_scans", "id = ?", w.scan.ID), "scans keep their history")
	assert.EqualValues(t, 1, countRows(t, "shadow_scan_connections", "scan_id = ?", w.scan.ID),
		"a scan still names the connection it covered")
}

func TestShadowDeletingAScanNeedsItsSightingsDeletedFirst(t *testing.T) {
	w := newShadowWorld(t)
	gormDB := db.GetDB()

	require.Error(t, gormDB.Where("org_id = ? AND id = ?", w.org, w.scan.ID).Delete(&models.ShadowScan{}).Error,
		"shadow_scan_findings.scan_id does not cascade (rule 7)")

	require.NoError(t, gormDB.Where("scan_id = ?", w.scan.ID).Delete(&models.ShadowScanFinding{}).Error)
	require.NoError(t, gormDB.Where("org_id = ? AND id = ?", w.org, w.scan.ID).Delete(&models.ShadowScan{}).Error)
	assert.Zero(t, countRows(t, "shadow_scan_connections", "scan_id = ?", w.scan.ID))
	assert.EqualValues(t, 1, countRows(t, "shadow_findings", "id = ?", w.finding.ID), "the agent stays")
}

func TestShadowLinkedAgentKeepsTheAgentUntilUnlinked(t *testing.T) {
	w := newShadowWorld(t)
	gormDB := db.GetDB()
	agentID := ensureAgent(t, w.org.String(), "shadow-project", "support-bot")

	require.NoError(t, gormDB.Model(&models.ShadowFinding{}).Where("id = ?", w.finding.ID).
		Update("linked_agent_id", agentID).Error)
	require.Error(t, gormDB.Where("id = ?", agentID).Delete(&models.Agent{}).Error,
		"an agent a finding is linked to cannot be deleted until the finding is unlinked")

	missing := uuid.New()
	require.Error(t, gormDB.Model(&models.ShadowFinding{}).Where("id = ?", w.finding.ID).
		Update("linked_agent_id", missing).Error, "a finding links to an existing agent only")

	require.NoError(t, gormDB.Model(&models.ShadowFinding{}).Where("id = ?", w.finding.ID).
		Update("linked_agent_id", nil).Error)
	require.NoError(t, gormDB.Where("id = ?", agentID).Delete(&models.Agent{}).Error)
}
