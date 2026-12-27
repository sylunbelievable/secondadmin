package db

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// CanonicalKey contains only a fingerprint, including for sensitive runtime options.
type CanonicalKey [sha256.Size]byte
type ParsedPoolPlan struct {
	Writer        *pgx.ConnConfig
	Replicas      []*pgx.ConnConfig
	ReplicaLabels []string
}

func canonicalHost(host string) string {
	if filepath.IsAbs(host) {
		return host
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.String()
	}
	return strings.ToLower(host)
}

// pgx consumes these settings without retaining their original names on ConnConfig.
// Tokenize whole values so a quoted password cannot introduce a spurious option.
var keyword = regexp.MustCompile(`([^\s=]+)\s*=\s*('(?:[^'\\]|\\.)*'|(?:[^\s\\]|\\.)*)`)
var escape = regexp.MustCompile(`\\(.)`)

func connectionSettings(raw string) map[string]string {
	settings := map[string]string{}
	if strings.HasPrefix(raw, "postgres://") || strings.HasPrefix(raw, "postgresql://") {
		// pgx accepts multi-host URIs and treats '+' literally. The last
		// occurrence of a parameter wins, including the ssl=true alias.
		_, query, _ := strings.Cut(raw, "?")
		var sslLast bool
		for pair := range strings.SplitSeq(query, "&") {
			k, v, _ := strings.Cut(pair, "=")
			key, _ := url.PathUnescape(k)
			settings[key], _ = url.PathUnescape(v)
			if key == "ssl" || key == "sslmode" {
				sslLast = key == "ssl"
			}
		}
		if settings["ssl"] == "true" && sslLast {
			settings["sslmode"] = "require"
		}
	} else {
		for _, m := range keyword.FindAllStringSubmatch(raw, -1) {
			v := m[2]
			if strings.HasPrefix(v, "'") {
				v = v[1 : len(v)-1]
			}
			settings[m[1]] = escape.ReplaceAllString(v, "$1")
		}
	}
	out := map[string]string{}
	for _, key := range []string{"sslmode", "sslcert", "sslkey", "sslrootcert", "sslpassword", "target_session_attrs", "service", "servicefile"} {
		v, ok := settings[key]
		if !ok {
			v = os.Getenv("PG" + strings.ToUpper(key))
		}
		if v == "" {
			switch key {
			case "sslmode":
				v = "prefer"
			case "target_session_attrs":
				v = "any"
			}
		}
		out[key] = v
	}
	return out
}

func CanonicalizeDSN(raw string) (*pgx.ConnConfig, CanonicalKey, error) {
	cc, err := pgx.ParseConfig(raw)
	if err != nil {
		return nil, CanonicalKey{}, errors.New("invalid PostgreSQL connection settings")
	}
	type endpoint struct {
		Host string
		Port uint16
		TLS  bool
	}
	hosts := []endpoint{{canonicalHost(cc.Host), cc.Port, cc.TLSConfig != nil}}
	for _, f := range cc.Fallbacks {
		hosts = append(hosts, endpoint{canonicalHost(f.Host), f.Port, f.TLSConfig != nil})
	}
	params := cc.RuntimeParams
	var zoneKey string
	for k := range params {
		if strings.EqualFold(k, "timezone") {
			if zoneKey != "" {
				return nil, CanonicalKey{}, errors.New("ambiguous PostgreSQL timezone settings")
			}
			zoneKey = k
		}
	}
	if zoneKey != "" && zoneKey != "timezone" {
		params = maps.Clone(params)
		params["timezone"] = params[zoneKey]
		delete(params, zoneKey)
	}
	// JSON sorts map keys and preserves boundaries between fields and hosts.
	identity, err := json.Marshal([]any{
		hosts, cc.Database, cc.User, sha256.Sum256([]byte(cc.Password)),
		connectionSettings(raw), cc.SSLNegotiation, cc.SSLCertMode,
		cc.ChannelBinding, cc.RequireAuth, cc.KerberosSrvName, cc.KerberosSpn,
		cc.MinProtocolVersion, cc.MaxProtocolVersion, cc.DefaultQueryExecMode,
		cc.ConnectTimeout, cc.StatementCacheCapacity, cc.DescriptionCacheCapacity, params,
	})
	if err != nil {
		return nil, CanonicalKey{}, errors.New("cannot fingerprint PostgreSQL settings")
	}
	return cc, sha256.Sum256(identity), nil
}

func DeduplicateDSNs(writeDSN string, readDSNs []string) (ParsedPoolPlan, error) {
	writer, key, err := CanonicalizeDSN(writeDSN)
	if err != nil {
		return ParsedPoolPlan{}, err
	}
	plan := ParsedPoolPlan{Writer: writer}
	seen := map[CanonicalKey]bool{key: true}
	for i, raw := range readDSNs {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		cc, key, err := CanonicalizeDSN(raw)
		if err != nil {
			return ParsedPoolPlan{}, fmt.Errorf("replica %d: %w", i, err)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		plan.ReplicaLabels = append(plan.ReplicaLabels, fmt.Sprintf("replica-%d", len(plan.Replicas)))
		plan.Replicas = append(plan.Replicas, cc)
	}
	return plan, nil
}
