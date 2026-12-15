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

package services

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/wso2/agent-manager/agent-manager-service/audit"
	"github.com/wso2/agent-manager/agent-manager-service/config"
	"github.com/wso2/agent-manager/agent-manager-service/models"
	"github.com/wso2/agent-manager/agent-manager-service/pkg/httpx"
	"github.com/wso2/agent-manager/agent-manager-service/repositories/repomocks"
	"github.com/wso2/agent-manager/agent-manager-service/utils"
)

const shadowScanTestToken = "eyJ.scan-token.SECRET"

// stubScanTokenIssuer is a ShadowScanTokenIssuer with a func field.
type stubScanTokenIssuer struct {
	IssueScanTokenFunc func(ctx context.Context, ouID string) (string, time.Time, error)
}

func (s *stubScanTokenIssuer) IssueScanToken(ctx context.Context, ouID string) (string, time.Time, error) {
	return s.IssueScanTokenFunc(ctx, ouID)
}

func shadowRunner(issuer ShadowScanTokenIssuer) ShadowScanRunner {
	return ShadowScanRunner{
		Issuer: issuer, AMPURL: "https://amp.example.com",
		Image: "ghcr.io/wso2/amp-agent-discovery-scanner:v1.1.0",
	}
}

func newRunnerShadowSvc(repo *repomocks.ShadowAgentRepositoryMock, runner ShadowScanRunner) ShadowAgentService {
	return NewShadowAgentServiceWithScanRunner(repo, ShadowConnectors{}, fakeAgentLookup{}, discardLogger(), runner)
}

// shadowRepoWith returns a repository holding one connection of provider.
func shadowRepoWith(conn models.ShadowConnection) *repomocks.ShadowAgentRepositoryMock {
	return &repomocks.ShadowAgentRepositoryMock{
		GetConnectionFunc: func(_ context.Context, orgID uuid.UUID, id uuid.UUID) (*models.ShadowConnection, error) {
			if orgID != shadowTestOrg || id != conn.ID {
				return nil, gorm.ErrRecordNotFound
			}
			c := conn
			return &c, nil
		},
	}
}

func TestShadowCreateRunnerScan_CreatesPendingScanAndReturnsParts(t *testing.T) {
	conn := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Name: "GitHub", Provider: models.ShadowProviderGitHub}
	repo := shadowRepoWith(conn)
	var created *models.ShadowScan
	repo.CreatePendingScanFunc = func(_ context.Context, s *models.ShadowScan) error {
		created = s
		return nil
	}
	exp := time.Date(2026, 11, 17, 11, 0, 0, 0, time.UTC)
	issuer := &stubScanTokenIssuer{IssueScanTokenFunc: func(_ context.Context, ouID string) (string, time.Time, error) {
		assert.Nil(t, created, "the token is obtained before the scan is created")
		assert.Equal(t, shadowTestOU, ouID)
		return shadowScanTestToken, exp, nil
	}}
	rec := &recordingAuditor{}
	ctx := audit.WithRecorder(context.Background(), rec)

	got, err := newRunnerShadowSvc(repo, shadowRunner(issuer)).CreateRunnerScan(ctx, shadowTestOU, conn.ID,
		models.ShadowScanOptions{AIReview: true, DirectUpload: true})
	require.NoError(t, err)

	require.NotNil(t, created)
	assert.Equal(t, models.ShadowScanPending, created.Status)
	assert.Equal(t, shadowTestOrg, created.OrgID)
	assert.Equal(t, []string{conn.ID.String()}, created.ConnectionIDs)
	assert.Equal(t, models.ShadowScanOptions{AIReview: true, DirectUpload: true}, created.Options)
	wantHash := sha256.Sum256([]byte(shadowScanTestToken))
	assert.Equal(t, wantHash[:], created.ScanTokenSHA256, "the scan keeps the token's hash")
	assert.NotContains(t, string(created.ScanTokenSHA256), shadowScanTestToken, "and never the token")
	assert.NotContains(t, fmt.Sprintf("%+v", *created), shadowScanTestToken)
	assert.Equal(t, created.ID, got.ScanID)
	assert.Equal(t, shadowScanTestToken, got.Token)
	assert.Equal(t, exp, got.ExpiresAt)
	assert.Equal(t, "https://amp.example.com", got.AMPURL)
	assert.Equal(t, "ghcr.io/wso2/amp-agent-discovery-scanner:v1.1.0", got.Image)

	require.Len(t, rec.events, 2, "intent and outcome")
	assert.Equal(t, audit.ActionShadowScanTokenIssue, rec.events[0].Action)
	assert.Equal(t, audit.OutcomeUnknown, rec.events[0].Outcome)
	assert.Equal(t, audit.OutcomeSuccess, rec.events[1].Outcome)
	for _, e := range rec.events {
		assert.NotContains(t, fmt.Sprint(e), shadowScanTestToken, "the token never reaches the audit trail")
	}
}

func TestShadowCreateRunnerScan_RefusesWithoutAuditTrail(t *testing.T) {
	conn := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Provider: models.ShadowProviderGitHub}
	// CreatePendingScanFunc and the issuer are nil: reaching either panics.
	svc := newRunnerShadowSvc(shadowRepoWith(conn), shadowRunner(&stubScanTokenIssuer{}))
	_, err := svc.CreateRunnerScan(context.Background(), shadowTestOU, conn.ID, models.ShadowScanOptions{DirectUpload: true})
	require.ErrorIs(t, err, audit.ErrRecorderUnavailable)
}

// Without direct upload no token is issued (the issuer's func is nil, so a
// call panics) and the scan is audited as created, not as a token issue, but
// the pending scan is created and the command's parts are returned.
func TestShadowCreateRunnerScan_WithoutDirectUploadIssuesNoToken(t *testing.T) {
	conn := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Name: "GitHub", Provider: models.ShadowProviderGitHub}
	repo := shadowRepoWith(conn)
	var created *models.ShadowScan
	repo.CreatePendingScanFunc = func(_ context.Context, s *models.ShadowScan) error {
		created = s
		return nil
	}
	rec := &recordingAuditor{}
	ctx := audit.WithRecorder(context.Background(), rec)

	got, err := newRunnerShadowSvc(repo, shadowRunner(&stubScanTokenIssuer{})).CreateRunnerScan(ctx, shadowTestOU, conn.ID,
		models.ShadowScanOptions{AIReview: true})
	require.NoError(t, err)
	require.NotNil(t, created)
	assert.Equal(t, models.ShadowScanPending, created.Status)
	assert.Equal(t, models.ShadowScanOptions{AIReview: true}, created.Options, "directUpload is stored as false")
	assert.Nil(t, created.ScanTokenSHA256, "no token, so no token hash")
	assert.Equal(t, created.ID, got.ScanID)
	assert.Empty(t, got.Token)
	assert.True(t, got.ExpiresAt.IsZero())
	assert.Equal(t, "https://amp.example.com", got.AMPURL)
	assert.Equal(t, "ghcr.io/wso2/amp-agent-discovery-scanner:v1.1.0", got.Image)
	require.Len(t, rec.events, 1, "one semantic record replaces the route's token-issue envelope")
	assert.Equal(t, audit.ActionShadowScanCreate, rec.events[0].Action)
	assert.Equal(t, shadowTestOU, rec.events[0].OUID)
	for _, e := range rec.events {
		assert.NotEqual(t, audit.ActionShadowScanTokenIssue, e.Action, "no token, so no token audit")
	}
}

func TestShadowCreateRunnerScan_MintFailureLeavesNoScan(t *testing.T) {
	conn := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Provider: models.ShadowProviderGitHub}
	// CreatePendingScanFunc is nil: creating a scan after a failed mint panics.
	repo := shadowRepoWith(conn)
	signingDown := errors.New("active signing key not found")
	issuer := &stubScanTokenIssuer{IssueScanTokenFunc: func(context.Context, string) (string, time.Time, error) {
		return "", time.Time{}, signingDown
	}}
	rec := &recordingAuditor{}
	ctx := audit.WithRecorder(context.Background(), rec)

	got, err := newRunnerShadowSvc(repo, shadowRunner(issuer)).CreateRunnerScan(ctx, shadowTestOU, conn.ID,
		models.ShadowScanOptions{DirectUpload: true})
	require.Error(t, err)
	assert.Nil(t, got)
	assert.ErrorIs(t, err, signingDown)
	assert.Empty(t, repo.CreatePendingScanCalls(), "a failed mint leaves no pending scan")
	require.Len(t, rec.events, 2)
	assert.Equal(t, audit.OutcomeFailure, rec.events[1].Outcome)
}

func TestShadowCreateRunnerScan_CreateScanFailureDropsTheToken(t *testing.T) {
	conn := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Provider: models.ShadowProviderGitHub}
	repo := shadowRepoWith(conn)
	repo.CreatePendingScanFunc = func(context.Context, *models.ShadowScan) error { return errors.New("db down") }
	issuer := &stubScanTokenIssuer{IssueScanTokenFunc: func(context.Context, string) (string, time.Time, error) {
		return shadowScanTestToken, time.Now().Add(time.Hour), nil
	}}
	rec := &recordingAuditor{}
	ctx := audit.WithRecorder(context.Background(), rec)

	got, err := newRunnerShadowSvc(repo, shadowRunner(issuer)).CreateRunnerScan(ctx, shadowTestOU, conn.ID,
		models.ShadowScanOptions{DirectUpload: true})
	require.Error(t, err)
	assert.Nil(t, got, "no token without a scan")
	assert.NotContains(t, err.Error(), shadowScanTestToken)
	require.Len(t, rec.events, 2)
	assert.Equal(t, audit.OutcomeFailure, rec.events[1].Outcome)
	for _, e := range rec.events {
		assert.NotContains(t, fmt.Sprint(e), shadowScanTestToken)
	}
}

// A platform deleted after it was read but before its scan was created is
// not found: no pending scan is left waiting for a platform that is gone.
func TestShadowCreateRunnerScan_PlatformDeletedMeanwhile(t *testing.T) {
	conn := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Provider: models.ShadowProviderGitHub}
	repo := shadowRepoWith(conn)
	repo.CreatePendingScanFunc = func(context.Context, *models.ShadowScan) error { return gorm.ErrRecordNotFound }
	_, err := newRunnerShadowSvc(repo, shadowRunner(&stubScanTokenIssuer{})).
		CreateRunnerScan(auditableCtx(t), shadowTestOU, conn.ID, models.ShadowScanOptions{})
	require.ErrorIs(t, err, utils.ErrShadowConnectionNotFound)
}

func TestShadowCreateRunnerScan_RejectsInvalidRequests(t *testing.T) {
	cloud := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Provider: models.ShadowProviderOpenAI}
	source := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Provider: models.ShadowProviderGitHub}

	t.Run("cloud platform", func(t *testing.T) {
		svc := newRunnerShadowSvc(shadowRepoWith(cloud), shadowRunner(&stubScanTokenIssuer{}))
		_, err := svc.CreateRunnerScan(auditableCtx(t), shadowTestOU, cloud.ID, models.ShadowScanOptions{})
		assert.ErrorIs(t, err, httpx.ErrInvalidInput)
	})
	t.Run("connection not found", func(t *testing.T) {
		svc := newRunnerShadowSvc(shadowRepoWith(source), shadowRunner(&stubScanTokenIssuer{}))
		_, err := svc.CreateRunnerScan(auditableCtx(t), shadowTestOU, uuid.New(), models.ShadowScanOptions{})
		assert.ErrorIs(t, err, utils.ErrShadowConnectionNotFound)
	})
	t.Run("repository failure is not not-found", func(t *testing.T) {
		repo := &repomocks.ShadowAgentRepositoryMock{
			GetConnectionFunc: func(context.Context, uuid.UUID, uuid.UUID) (*models.ShadowConnection, error) {
				return nil, errors.New("db down")
			},
		}
		_, err := newRunnerShadowSvc(repo, shadowRunner(&stubScanTokenIssuer{})).
			CreateRunnerScan(auditableCtx(t), shadowTestOU, source.ID, models.ShadowScanOptions{})
		require.Error(t, err)
		assert.NotErrorIs(t, err, utils.ErrShadowConnectionNotFound)
	})
}

func TestShadowCreateRunnerScan_NotSetUp(t *testing.T) {
	source := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Provider: models.ShadowProviderGitHub}
	tokens := &stubScanTokens{}
	with := func(edit func(*config.Config)) config.Config {
		cfg := config.Config{
			ServerPublicURL: "https://amp.example.com",
			ShadowRunner:    config.ShadowRunnerConfig{Image: "ghcr.io/wso2/amp-agent-discovery-scanner:v1.1.0"},
		}
		edit(&cfg)
		return cfg
	}
	tests := []struct {
		name    string
		cfg     config.Config
		want    []string
		notWant []string
	}{
		{
			name:    "no SERVER_PUBLIC_URL",
			cfg:     with(func(c *config.Config) { c.ServerPublicURL = "" }),
			want:    []string{"they need SERVER_PUBLIC_URL to be set"},
			notWant: []string{"SHADOW_RUNNER_IMAGE"},
		},
		{
			name:    "no image",
			cfg:     with(func(c *config.Config) { c.ShadowRunner.Image = " " }),
			want:    []string{"they need SHADOW_RUNNER_IMAGE to be set"},
			notWant: []string{"SERVER_PUBLIC_URL"},
		},
		{
			name: "both",
			cfg:  config.Config{},
			want: []string{"they need SERVER_PUBLIC_URL and SHADOW_RUNNER_IMAGE to be set"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// The issuer's func is nil and CreatePendingScanFunc is nil:
			// reaching either panics.
			runner := NewShadowScanRunner(tc.cfg, tokens, discardLogger())
			_, err := newRunnerShadowSvc(shadowRepoWith(source), runner).
				CreateRunnerScan(auditableCtx(t), shadowTestOU, source.ID, models.ShadowScanOptions{DirectUpload: true})
			require.ErrorIs(t, err, utils.ErrShadowScanCommandUnavailable)
			for _, w := range tc.want {
				assert.Contains(t, err.Error(), w)
			}
			for _, w := range tc.notWant {
				assert.NotContains(t, err.Error(), w)
			}
		})
	}

	// NewShadowAgentService refuses scan commands as not set up, without
	// naming a setting it cannot know is missing.
	_, err := NewShadowAgentService(shadowRepoWith(source), ShadowConnectors{}, fakeAgentLookup{}, discardLogger()).
		CreateRunnerScan(auditableCtx(t), shadowTestOU, source.ID, models.ShadowScanOptions{})
	require.ErrorIs(t, err, utils.ErrShadowScanCommandUnavailable)
	assert.Equal(t, utils.ErrShadowScanCommandUnavailable.Error(), err.Error())
}

func TestNewShadowScanRunner(t *testing.T) {
	tokens := &stubScanTokens{}
	cfg := config.Config{ServerPublicURL: "https://amp.example.com/"}
	cfg.ShadowRunner.Image = " img "

	runner := NewShadowScanRunner(cfg, tokens, discardLogger())
	assert.Same(t, tokens, runner.Issuer, "scan tokens are signed by the service's token signer")
	assert.Equal(t, "https://amp.example.com", runner.AMPURL)
	assert.Equal(t, "img", runner.Image)
	assert.Empty(t, runner.unavailable)

	// SHADOW_RUNNER_AMP_URL, when set, is the address the command publishes to.
	cfg.ShadowRunner.AMPURL = " http://host.docker.internal:9000/ "
	runner = NewShadowScanRunner(cfg, tokens, discardLogger())
	assert.Equal(t, "http://host.docker.internal:9000", runner.AMPURL)

	// Without an image the service still starts, and scan commands are off
	// and say why.
	cfg.ShadowRunner.Image = ""
	runner = NewShadowScanRunner(cfg, tokens, discardLogger())
	assert.Contains(t, runner.unavailable, "they need SHADOW_RUNNER_IMAGE to be set")
}

// stubScanTokens is a ShadowScanTokenSigner whose issue func is a
// stubScanTokenIssuer; it verifies nothing.
type stubScanTokens struct{ stubScanTokenIssuer }

func (*stubScanTokens) VerifyScanToken(string) (string, error) {
	return "", errors.New("not a scan token")
}
