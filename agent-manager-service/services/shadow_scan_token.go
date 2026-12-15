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
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// Scan tokens are signed with the agent token key, as workload tokens are, so
// they work whichever way operators sign in (a users file, the bundled
// ThunderID or another identity provider). They are told apart from agent,
// workload and sign-in tokens by their issuer, audience and type header: the
// sign-in check never accepts their issuer, and the scan publisher accepts
// nothing else.
const (
	// ShadowScanTokenIssuerName is the iss of every scan token. It must never be
	// one of the sign-in issuers (KEY_MANAGER_ISSUER).
	ShadowScanTokenIssuerName = "agent-manager-service/shadow-scan"
	// ShadowScanTokenType is the typ header of every scan token.
	ShadowScanTokenType = "amp-shadow-scan+jwt"
	// ShadowScanTokenAudience is the aud of every scan token: the scan
	// publisher endpoint.
	ShadowScanTokenAudience = "amp-shadow-publisher"
	// ShadowScanTokenScope is the one scope a scan token carries. It is not a
	// role permission and is not registered in the identity provider: only a
	// scan token carries it, and only the scan publisher checks it.
	ShadowScanTokenScope = "amp:shadow_agent:publish"
)

// ShadowScanTokenSigner issues the scan tokens source code scan commands
// publish their results with, and verifies them at the scan publisher.
type ShadowScanTokenSigner interface {
	ShadowScanTokenIssuer
	// VerifyScanToken returns the organization (OU id) a scan token acts for,
	// or an error for any other token, an expired one included.
	VerifyScanToken(token string) (ouID string, err error)
}

var _ ShadowScanTokenSigner = (*agentTokenManagerService)(nil)

type shadowScanClaims struct {
	jwt.RegisteredClaims
	OuID  string `json:"ouId"`
	Scope string `json:"scope"`
}

// IssueScanToken signs a scan token for the organization, valid for
// shadowScanTokenLife.
func (s *agentTokenManagerService) IssueScanToken(_ context.Context, ouID string) (string, time.Time, error) {
	if _, err := uuid.Parse(ouID); err != nil {
		// A token naming no organization could act for any.
		return "", time.Time{}, fmt.Errorf("a scan token needs an organization: %q is not an OU id", ouID)
	}
	now := time.Now()
	exp := now.Add(shadowScanTokenLife)
	claims := shadowScanClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    ShadowScanTokenIssuerName,
			Subject:   ouID,
			Audience:  jwt.ClaimStrings{ShadowScanTokenAudience},
			ID:        uuid.NewString(),
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
		OuID:  ouID,
		Scope: ShadowScanTokenScope,
	}
	s.keyPairMutex.RLock()
	keyPair, ok := s.keyPairs[s.activeKeyID]
	s.keyPairMutex.RUnlock()
	if !ok {
		return "", time.Time{}, fmt.Errorf("active signing key not found: %s", s.activeKeyID)
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = keyPair.KeyID
	token.Header["typ"] = ShadowScanTokenType
	signed, err := token.SignedString(keyPair.PrivateKey)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("failed to sign the scan token: %w", err)
	}
	return signed, exp, nil
}

// VerifyScanToken checks the token's type header, signature, issuer,
// audience, expiry and scope, and returns the organization it names.
func (s *agentTokenManagerService) VerifyScanToken(token string) (string, error) {
	var claims shadowScanClaims
	parsed, err := jwt.ParseWithClaims(token, &claims, func(t *jwt.Token) (any, error) {
		if typ, _ := t.Header["typ"].(string); typ != ShadowScanTokenType {
			return nil, errors.New("not a scan token")
		}
		kid, _ := t.Header["kid"].(string)
		s.keyPairMutex.RLock()
		defer s.keyPairMutex.RUnlock()
		kp, ok := s.keyPairs[kid]
		if !ok {
			return nil, fmt.Errorf("unknown key %q", kid)
		}
		return kp.PublicKey, nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodRS256.Alg()}), jwt.WithIssuer(ShadowScanTokenIssuerName),
		jwt.WithAudience(ShadowScanTokenAudience), jwt.WithExpirationRequired())
	if err != nil {
		return "", err
	}
	if !parsed.Valid || len(claims.Audience) != 1 {
		return "", errors.New("malformed scan token")
	}
	// Exactly the one scope: a token carrying more is not one this service
	// issued.
	if strings.TrimSpace(claims.Scope) != ShadowScanTokenScope {
		return "", errors.New("the token does not carry the scan publish scope alone")
	}
	if _, err := uuid.Parse(claims.OuID); err != nil {
		return "", errors.New("the scan token names no organization")
	}
	return claims.OuID, nil
}
