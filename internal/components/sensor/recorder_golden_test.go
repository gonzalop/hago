package sensor

import (
	"testing"

	"github.com/gonzalop/hago/internal/recorder/statstest"
)

// testdata/golden/recorder/statistics_<backend>.json is written by
// tools/golden/statistics_cases.py (run.sh statistics): sensor states set
// at given times, the statistics compiled for given periods (or the
// missing ones), and the statistics queries, with what HA answered.

func TestGoldenStatisticsSQLite(t *testing.T) { replayStats(t, "sqlite") }

// TestGoldenStatisticsMariaDB needs HAGO_MARIADB_URL (a throwaway server).
func TestGoldenStatisticsMariaDB(t *testing.T) { replayStats(t, "mariadb") }

func replayStats(t *testing.T, backend string) {
	statstest.Replay(t, "statistics", backend, func(*testing.T) statstest.Hooks {
		return statstest.Hooks{Platforms: func(e *statstest.Env) {
			e.R.RegisterPlatform(Domain, NewRecorderPlatform(e.H, e.R, e.Log, nil))
		}}
	})
}
