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
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/wso2/agent-manager/agent-manager-service/audit"
	"github.com/wso2/agent-manager/agent-manager-service/clients/requests"
	"github.com/wso2/agent-manager/agent-manager-service/config"
	"github.com/wso2/agent-manager/agent-manager-service/models"
	"github.com/wso2/agent-manager/agent-manager-service/pkg/httpx"
	"github.com/wso2/agent-manager/agent-manager-service/rbac"
	"github.com/wso2/agent-manager/agent-manager-service/repositories"
	sa "github.com/wso2/agent-manager/agent-manager-service/services/shadowagents"
	"github.com/wso2/agent-manager/agent-manager-service/utils"
)

const (
	// shadowScanTokenRequestTimeout bounds the identity provider call,
	// including its retries.
	shadowScanTokenRequestTimeout = 10 * time.Second
	// shadowScanTokenMinValidity is the least lifetime a scan token may have
	// left when it is issued. The identity provider issues one-hour tokens, so
	// asking for the full hour would refuse every token.
	shadowScanTokenMinValidity = 50 * time.Minute
	// shadowScanTokenLife is how long a scan token lives. A scan created
	// longer ago cannot be published with a scan token any more: its own
	// token has expired, and its results file is uploaded from the console.
	shadowScanTokenLife = time.Hour
)

// ShadowRunnerScan is a pending source code scan and the parts of the scan
// command that runs it. The token is handed out once and never stored (only
// its SHA-256, which binds it to the scan); it is empty, with a zero
// ExpiresAt, when the scan was created without direct upload.
type ShadowRunnerScan struct {
	ScanID    uuid.UUID
	Token     string
	ExpiresAt time.Time
	AMPURL    string
	Image     string
}

// ShadowScanTokenIssuer obtains the token a source code scan command
// publishes its results with: an access token for the organization carrying
// the amp:shadow_agent:publish scope and nothing else.
type ShadowScanTokenIssuer interface {
	IssueScanToken(ctx context.Context, ouID string) (token string, expiresAt time.Time, err error)
}

// ShadowScanRunner is what this deployment gives a source code scan command.
// A zero value refuses every scan command as not set up.
type ShadowScanRunner struct {
	// Issuer is nil when direct upload is unavailable (see
	// config.Config.ShadowScanDirectUploadUnavailable): a scan command then
	// writes a results file, which a signed-in user uploads.
	Issuer ShadowScanTokenIssuer
	// ClientID is the client the scan tokens are issued to
	// (SHADOW_RUNNER_CLIENT_ID), for the audit trail.
	ClientID string
	// AMPURL is SHADOW_RUNNER_AMP_URL, else SERVER_PUBLIC_URL, without a
	// trailing slash; empty when neither is set.
	AMPURL string
	// Image is the scan command's container image; empty when
	// SHADOW_RUNNER_IMAGE is unset and this build has no published runner.
	Image string
	// unavailable says why scan commands are refused: AMPURL or Image
	// missing. Empty on a zero value, which is refused as not set up.
	unavailable string
	// directUploadUnavailable says why direct upload is refused while Issuer
	// is nil.
	directUploadUnavailable string
}

// NewShadowScanRunner builds the scan command settings from the config. A
// missing SERVER_PUBLIC_URL or image (SHADOW_RUNNER_IMAGE, which has no
// default on a build whose runner was never published, such as a source
// build) does not stop the service: creating a scan command is then refused
// with a message saying why. Direct upload needs a scan token from the
// sign-in ThunderID (THUNDER_BASE_URL), so it is refused, with the reason, while users do not
// sign in through it or the scan client is missing or may not be used; a scan
// command without direct upload still works. The scan token is never
// obtained with IDP_CLIENT_ID.
func NewShadowScanRunner(cfg config.Config, logger *slog.Logger) ShadowScanRunner {
	runner := ShadowScanRunner{
		Issuer:                  nil,
		ClientID:                strings.TrimSpace(cfg.ShadowRunner.ClientID),
		AMPURL:                  shadowRunnerAMPURL(cfg),
		Image:                   cfg.ShadowRunner.Image,
		unavailable:             "",
		directUploadUnavailable: cfg.ShadowScanDirectUploadUnavailable(),
	}
	missing := []string{}
	if runner.AMPURL == "" {
		missing = append(missing, "SERVER_PUBLIC_URL")
	}
	if runner.Image == "" {
		missing = append(missing, "SHADOW_RUNNER_IMAGE")
	}
	if len(missing) > 0 {
		runner.unavailable = "they need " + joinWithAnd(missing) + " to be set"
		logger.Info("Source code scan commands are off", "reason", runner.unavailable)
		return runner
	}
	if runner.directUploadUnavailable != "" {
		logger.Info("Source code scan commands cannot upload their results themselves",
			"reason", runner.directUploadUnavailable)
		return runner
	}
	tokenURL, httpClient := shadowScanTokenEndpoint(cfg)
	runner.Issuer = &shadowScanTokenIssuer{
		minter: newOrgClientTokenMinter(tokenURL, runner.ClientID, cfg.ShadowRunner.ClientSecret,
			"", cfg.ShadowRunner.OrgTokenEndpointEnabled,
			requests.NewRetryableHTTPClient(httpClient)),
	}
	return runner
}

// shadowScanTokenEndpoint is the sign-in ThunderID's token endpoint and the
// client that reaches it. When THUNDER_RESOLVE_TO_HOST is set, THUNDER_BASE_URL
// (the issuer) is not reachable from here: every request is dialled to that
// host over plain HTTP instead, keeping the public host name, as the platform
// ThunderID client does (thundersvc.NewThunderClientWithDialOverride).
func shadowScanTokenEndpoint(cfg config.Config) (string, *http.Client) {
	tokenURL := cfg.ShadowScanTokenURL()
	resolveToHost := strings.TrimSpace(cfg.Thunder.ResolveToHost)
	if resolveToHost == "" {
		return tokenURL, &http.Client{}
	}
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, resolveToHost)
		},
	}}
	return "http://" + strings.TrimPrefix(strings.TrimPrefix(tokenURL, "https://"), "http://"), client
}

// joinWithAnd joins items as "a", "a and b" or "a, b and c".
func joinWithAnd(items []string) string {
	if len(items) <= 1 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// shadowRunnerAMPURL is the address the scan command publishes to:
// SHADOW_RUNNER_AMP_URL when set, else SERVER_PUBLIC_URL.
func shadowRunnerAMPURL(cfg config.Config) string {
	u := strings.TrimSpace(cfg.ShadowRunner.AMPURL)
	if u == "" {
		u = strings.TrimSpace(cfg.ServerPublicURL)
	}
	return strings.TrimRight(u, "/")
}

type shadowScanTokenIssuer struct {
	minter *orgClientTokenMinter
}

func (i *shadowScanTokenIssuer) IssueScanToken(ctx context.Context, ouID string) (string, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, shadowScanTokenRequestTimeout)
	defer cancel()
	return i.minter.mint(ctx, ouID, rbac.ShadowAgentPublish.Scope(), shadowScanTokenMinValidity)
}

// NewShadowAgentServiceWithScanRunner creates a ShadowAgentService that
// creates source code scan commands and accepts their results when runner is
// set up. NewShadowAgentService creates one that refuses scan commands.
func NewShadowAgentServiceWithScanRunner(
	repo repositories.ShadowAgentRepository, connectors ShadowConnectors, agents ShadowAgentLookup,
	logger *slog.Logger, runner ShadowScanRunner,
) ShadowAgentService {
	return &shadowAgentService{
		repo: repo, connectors: connectors, agents: agents, logger: logger, now: time.Now,
		runner: runner,
	}
}

func (s *shadowAgentService) CreateRunnerScan(
	ctx context.Context, ouID string, id uuid.UUID, opts models.ShadowScanOptions,
) (*ShadowRunnerScan, error) {
	c, err := s.loadConnection(ctx, ouID, id)
	if err != nil {
		return nil, err
	}
	if spec, ok := sa.Provider(c.Provider); !ok || !spec.SourceHost {
		return nil, fmt.Errorf("%w: only source code repository connections (GitHub) have a scan command",
			httpx.ErrInvalidInput)
	}
	if s.runner.AMPURL == "" || s.runner.Image == "" {
		err := utils.ErrShadowScanCommandUnavailable
		if s.runner.unavailable != "" {
			err = fmt.Errorf("%w: %s", utils.ErrShadowScanCommandUnavailable, s.runner.unavailable)
		}
		s.logger.Warn("Refused a source code scan command", "ouID", ouID, "reason", err.Error())
		return nil, err
	}
	if opts.DirectUpload && s.runner.Issuer == nil {
		err := fmt.Errorf("%w: direct upload is not available: %s; upload the results file instead",
			utils.ErrShadowScanCommandUnavailable, s.runner.directUploadUnavailable)
		s.logger.Warn("Refused a source code scan command", "ouID", ouID, "reason", err.Error())
		return nil, err
	}

	scanID := uuid.New()
	if !opts.DirectUpload {
		// No token: the results file is uploaded from the console by a
		// signed-in user, so there is no credential to account for. Record
		// the scan it created, so the trail does not say a token was issued.
		out, err := s.createPendingRunnerScan(ctx, ouID, c.ID, scanID, opts, "", time.Time{})
		if err != nil {
			return nil, err
		}
		audit.Record(ctx, audit.ActionShadowScanCreate,
			audit.Org(ouID),
			audit.ResourceNamed(audit.ResourceShadowConnection, c.ID.String(), c.Name))
		return out, nil
	}
	// Handing out a live token for the organization: record the intent first
	// and refuse to proceed if the trail is unavailable.
	attempt, err := audit.Begin(ctx, audit.ActionShadowScanTokenIssue,
		audit.Org(ouID),
		audit.ResourceNamed(audit.ResourceShadowConnection, c.ID.String(), c.Name),
		audit.Detail("provider", c.Provider),
		audit.Detail("scanId", scanID.String()),
		audit.Detail("clientId", s.runner.ClientID),
		audit.Detail("aiReview", opts.AIReview),
	)
	if err != nil {
		return nil, err
	}
	out, err := s.startRunnerScan(ctx, ouID, c.ID, scanID, opts)
	attempt.Complete(ctx, err)
	return out, err
}

// startRunnerScan obtains the token, then creates the pending scan. A token
// that could not be issued leaves no scan behind, and a token whose scan could
// not be created is dropped unseen, so a token is never handed out without a
// scan to publish to.
func (s *shadowAgentService) startRunnerScan(
	ctx context.Context, ouID string, connectionID, scanID uuid.UUID, opts models.ShadowScanOptions,
) (*ShadowRunnerScan, error) {
	token, expiresAt, err := s.runner.Issuer.IssueScanToken(ctx, ouID)
	if err != nil {
		return nil, fmt.Errorf("failed to issue the scan token: %w", err)
	}
	return s.createPendingRunnerScan(ctx, ouID, connectionID, scanID, opts, token, expiresAt)
}

// createPendingRunnerScan creates the pending scan and returns the parts of
// its scan command, with token when the scan has one.
func (s *shadowAgentService) createPendingRunnerScan(
	ctx context.Context, ouID string, connectionID, scanID uuid.UUID, opts models.ShadowScanOptions,
	token string, expiresAt time.Time,
) (*ShadowRunnerScan, error) {
	orgID, err := shadowOrgID(ouID)
	if err != nil {
		return nil, err
	}
	scan := &models.ShadowScan{
		ID:            scanID,
		OrgID:         orgID,
		Status:        models.ShadowScanPending,
		ConnectionIDs: []string{connectionID.String()},
		Options:       opts,
		Results:       []models.ShadowScanConnectionResult{},
		RequestedBy:   shadowOptional(audit.BuildEvent(ctx, audit.ActionShadowScanTokenIssue).ActorID),
	}
	if token != "" {
		// Only its hash is kept, so a publish can be bound to this scan.
		sum := sha256.Sum256([]byte(token))
		scan.ScanTokenSHA256 = sum[:]
	}
	if err := s.repo.CreatePendingScan(ctx, scan); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// The platform was deleted after it was read.
			return nil, utils.ErrShadowConnectionNotFound
		}
		return nil, fmt.Errorf("failed to create the scan: %w", err)
	}
	return &ShadowRunnerScan{
		ScanID:    scanID,
		Token:     token,
		ExpiresAt: expiresAt,
		AMPURL:    s.runner.AMPURL,
		Image:     s.runner.Image,
	}, nil
}
