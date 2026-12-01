package ingesttoken

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/team-loco/loco/internal/jwssign"
)

const (
	Audience = "loco-ingest"
	JWKSPath = "/.well-known/loco-ingest-jwks.json"

	// purgeAudience marks a token that lets the API purge telemetry on the observability proxy.
	purgeAudience = "loco-telemetry-purge"

	keyUse = "sig"
)

var (
	ErrInvalid       = errors.New("invalid ingest token")
	ErrExpired       = errors.New("ingest token expired")
	ErrUnknownKey    = errors.New("ingest token signed by an unknown key")
	ErrMissingClaims = errors.New("ingest token lacks sub, jti, iat or exp")
)

var algorithms = []jose.SignatureAlgorithm{jose.EdDSA}

type Signer interface {
	KeyID(ctx context.Context) (string, error)
	Sign(ctx context.Context, keyID string, input []byte) ([]byte, error)
}

// ExpiredError is a token whose signature verified but whose lifetime has ended; it is ErrExpired.
type ExpiredError struct {
	ClusterID string
}

func (*ExpiredError) Error() string { return ErrExpired.Error() }

func (*ExpiredError) Is(target error) bool { return target == ErrExpired }

type Claims struct {
	ClusterID string
	Expiry    time.Time
}

func Sign(
	ctx context.Context,
	signer Signer,
	clusterID string,
	now time.Time,
	lifetime time.Duration,
) (string, time.Time, error) {
	return sign(ctx, signer, Audience, clusterID, now, lifetime)
}

// SignPurge signs a purge token for the API.
func SignPurge(ctx context.Context, signer Signer, now time.Time, lifetime time.Duration) (string, time.Time, error) {
	return sign(ctx, signer, purgeAudience, "loco-api", now, lifetime)
}

func sign(
	ctx context.Context,
	signer Signer,
	audience string,
	subject string,
	now time.Time,
	lifetime time.Duration,
) (string, time.Time, error) {
	keyID, err := signer.KeyID(ctx)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("ingest signing key: %w", err)
	}
	expiry := now.Add(lifetime)
	claims := jwt.Claims{
		Subject:  subject,
		Audience: jwt.Audience{audience},
		IssuedAt: jwt.NewNumericDate(now),
		Expiry:   jwt.NewNumericDate(expiry),
		ID:       rand.Text(),
	}
	token, err := jwssign.Sign(ctx, signer, keyID, claims)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sign ingest token: %w", err)
	}
	return token, expiry, nil
}

func PublicKey(keyID string, key ed25519.PublicKey) jose.JSONWebKey {
	return jose.JSONWebKey{Key: key, KeyID: keyID, Algorithm: string(jose.EdDSA), Use: keyUse}
}

func Verify(token string, keys jose.JSONWebKeySet, now time.Time) (Claims, error) {
	return verify(token, keys, Audience, now)
}

// VerifyPurge checks a purge token; an ingest token fails with ErrInvalid.
func VerifyPurge(token string, keys jose.JSONWebKeySet, now time.Time) (Claims, error) {
	return verify(token, keys, purgeAudience, now)
}

func verify(token string, keys jose.JSONWebKeySet, audience string, now time.Time) (Claims, error) {
	parsed, err := jwt.ParseSigned(token, algorithms)
	if err != nil {
		return Claims{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	matches := keys.Key(parsed.Headers[0].KeyID)
	if len(matches) == 0 {
		return Claims{}, ErrUnknownKey
	}
	var claims jwt.Claims
	if claimsErr := parsed.Claims(matches[0].Key, &claims); claimsErr != nil {
		return Claims{}, fmt.Errorf("%w: %w", ErrInvalid, claimsErr)
	}
	if claims.Subject == "" || claims.ID == "" || claims.IssuedAt == nil || claims.Expiry == nil {
		return Claims{}, ErrMissingClaims
	}
	expected := jwt.Expected{AnyAudience: jwt.Audience{audience}, Time: now}
	err = claims.ValidateWithLeeway(expected, jwt.DefaultLeeway)
	if errors.Is(err, jwt.ErrExpired) {
		return Claims{}, &ExpiredError{ClusterID: claims.Subject}
	}
	if err != nil {
		return Claims{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return Claims{ClusterID: claims.Subject, Expiry: claims.Expiry.Time()}, nil
}
