package spec

import (
	"fmt"
	"time"
)

// Limits of the plugin runtime. The runtime reads these constants, and
// LimitRows states them in the words of the contract.
const (
	PluginSourceBytes = 1 << 20
	BundleSourceBytes = 4 << 20

	RequestTimeout           = 15 * time.Minute
	TestTimeout              = 2 * time.Minute
	LifecycleTimeout         = 30 * time.Second
	ViewTimeout              = 30 * time.Second
	ViewActionTimeoutMinimum = time.Second
	ViewActionTimeoutMaximum = 15 * time.Minute
	ProxyFetchTimeout        = 2 * time.Minute
	TopLevelTimeout          = 5 * time.Second

	StackValues = 262144
	CallFrames  = 1000

	HTTPTimeoutMinimum = time.Second
	HTTPTimeoutMaximum = 15 * time.Minute
	HTTPBodyDefault    = 32 << 20
	HTTPBodyMaximum    = 64 << 20
	HTTPLineBytes      = 1 << 20
	HTTPRedirects      = 10
	HTTPParallel       = 8

	WebSocketsPerCall     = 4
	WebSocketMessageBytes = 16 << 20

	StorageNameBytes  = 256
	StorageValueBytes = 1 << 20
	StorageTTL        = 90 * 24 * time.Hour
	CacheBytes        = 64 << 20

	CredentialBlock       = 90 * 24 * time.Hour
	StatusTextBytes       = 200
	CredentialHookTimeout = 60 * time.Second
	DeleteHookLifetime    = 7 * 24 * time.Hour

	MetersPerProvider = 32

	MigrationObjectTimeout = 30 * time.Second
	MigrationStepTimeout   = 10 * time.Minute

	JobsPerProvider    = 8
	JobIntervalMinimum = time.Minute
	JobIntervalMaximum = 24 * time.Hour

	ViewStateBytes       = 256 << 10
	ViewNodes            = 2000
	ViewDepth            = 16
	ViewTimers           = 8
	ViewSessionsPerLogin = 32
	ViewLoaderRows       = 200
	ViewUploadBytes      = int64(128) << 30

	LocaleEntries    = 2000
	LocaleKeyBytes   = 128
	LocaleValueBytes = 1000

	LogFields     = 32
	LogValueBytes = 2048

	RandomBytes      = 4096
	ScryptCost       = 1 << 20
	PBKDF2Iterations = 10_000_000

	DecompressedBytes = 64 << 20

	DockerExecBytes         = 1 << 20
	DockerLogBytes          = 64 << 10
	DockerFilesBytes        = 1 << 20
	DockerComposeBytes      = 256 << 10
	DockerBuildContextBytes = 512 << 20
)

// LimitRow is one row of the contract's limits table with the phrases that
// state its values.
type LimitRow struct {
	Name    string
	Phrases []string
}

// LimitRows returns the limits as the contract words them.
func LimitRows() []LimitRow {
	return []LimitRow{
		{"Plugin file", []string{size(PluginSourceBytes), "with its libraries: " + size(BundleSourceBytes)}},
		{"Call timeout", []string{
			"requests: " + duration(RequestTimeout), "tests: " + duration(TestTimeout),
			"lifecycle: " + duration(LifecycleTimeout), "view actions: " + duration(ViewTimeout) + " default (" + duration(ViewActionTimeoutMinimum) + " to " + duration(ViewActionTimeoutMaximum) + ")", "view loaders: " + duration(ViewTimeout),
			"proxy fetch: " + duration(ProxyFetchTimeout), "top-level run of a new state: " + duration(TopLevelTimeout),
		}},
		{"Lua runtime", []string{fmt.Sprintf("%d call frames", CallFrames), fmt.Sprintf("%d values", StackValues)}},
		{"HTTP", []string{
			fmt.Sprintf("timeout %s to %s", duration(HTTPTimeoutMinimum), duration(HTTPTimeoutMaximum)),
			literal(HTTPBodyDefault) + " default", literal(HTTPBodyMaximum) + " maximum", "line " + literal(HTTPLineBytes),
			fmt.Sprintf("%d redirects", HTTPRedirects), fmt.Sprintf("%d parallel requests", HTTPParallel),
		}},
		{"WebSocket", []string{fmt.Sprintf("%d open per call", WebSocketsPerCall), "message " + literal(WebSocketMessageBytes)}},
		{"Storage", []string{
			fmt.Sprintf("key and namespace %d bytes", StorageNameBytes), "value " + literal(StorageValueBytes),
			"ttl up to " + duration(StorageTTL),
		}},
		{"Cache", []string{size(CacheBytes) + " per plugin"}},
		{"Credentials", []string{
			"cool up to " + duration(CredentialBlock), fmt.Sprintf("status text %d bytes", StatusTextBytes),
			fmt.Sprintf("hooks %d seconds", CredentialHookTimeout/time.Second),
			fmt.Sprintf("retried for %d days", DeleteHookLifetime/(24*time.Hour)),
		}},
		{"Meters", []string{fmt.Sprintf("%d per provider", MetersPerProvider)}},
		{"Migrations", []string{
			fmt.Sprintf("%d seconds per object", MigrationObjectTimeout/time.Second),
			fmt.Sprintf("%d minutes per step", MigrationStepTimeout/time.Minute),
		}},
		{"Jobs", []string{
			fmt.Sprintf("%d per provider", JobsPerProvider),
			fmt.Sprintf("from %s to %s", duration(JobIntervalMinimum), duration(JobIntervalMaximum)),
		}},
		{"Views", []string{
			"state " + literal(ViewStateBytes), fmt.Sprintf("%d nodes per render", ViewNodes),
			fmt.Sprintf("depth %d", ViewDepth), fmt.Sprintf("%d timers", ViewTimers),
			fmt.Sprintf("%d sessions per login", ViewSessionsPerLogin), fmt.Sprintf("%d rows per loaded window", ViewLoaderRows),
			"upload 128 GiB",
		}},
		{"Locales", []string{
			fmt.Sprintf("%d entries", LocaleEntries), fmt.Sprintf("key %d bytes", LocaleKeyBytes),
			fmt.Sprintf("value %d bytes", LocaleValueBytes),
		}},
		{"Logs", []string{fmt.Sprintf("%d fields", LogFields), fmt.Sprintf("%d bytes per value", LogValueBytes)}},
		{"Crypto", []string{
			fmt.Sprintf("random up to %d bytes", RandomBytes), "scrypt `n` up to 2^" + exponent(ScryptCost, 2),
			"pbkdf2 iterations up to 10^" + exponent(PBKDF2Iterations, 10),
		}},
		{"Compression", []string{"decompressed output " + literal(DecompressedBytes)}},
		{"Docker", []string{
			"`exec` output " + size(DockerExecBytes) + " per stream", "logs " + size(DockerLogBytes),
			"files " + size(DockerFilesBytes) + " per spec", "compose YAML " + size(DockerComposeBytes),
			"build context " + size(DockerBuildContextBytes),
		}},
	}
}

// size words a byte count as prose, such as 64 KiB.
func size(bytes int) string {
	if bytes%(1<<20) == 0 {
		return fmt.Sprintf("%d MiB", bytes>>20)
	}
	return fmt.Sprintf("%d KiB", bytes>>10)
}

// literal words a byte count as a plugin writes it, such as "64KiB".
func literal(bytes int) string {
	if bytes%(1<<20) == 0 {
		return fmt.Sprintf("`\"%dMiB\"`", bytes>>20)
	}
	return fmt.Sprintf("`\"%dKiB\"`", bytes>>10)
}

// duration words a duration as a plugin writes it, such as "15m".
func duration(value time.Duration) string {
	for _, unit := range []struct {
		size   time.Duration
		suffix string
	}{{24 * time.Hour, "d"}, {time.Hour, "h"}, {time.Minute, "m"}} {
		if value%unit.size == 0 {
			return fmt.Sprintf("`\"%d%s\"`", value/unit.size, unit.suffix)
		}
	}
	return fmt.Sprintf("`\"%ds\"`", value/time.Second)
}

func exponent(value, base int) string {
	power := 0
	for ; value > 1; value /= base {
		power++
	}
	return fmt.Sprint(power)
}
