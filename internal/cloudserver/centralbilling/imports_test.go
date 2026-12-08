package centralbilling

import (
	"testing"

	"github.com/marmutapp/superbased-observer/internal/testsupport/importpin"
)

// TestBoundaryImports pins centralbilling as an HTTP client of SandHold
// billing only: no database, no Paddle client (Observer's own Paddle path
// stays in seatbilling and api; the billing service holds its own keys).
func TestBoundaryImports(t *testing.T) {
	importpin.Check(t, importpin.Spec{
		Forbidden: []string{
			"database/sql",
			"github.com/jackc/pgx/v5",
			"github.com/jackc/pgx/v5/pgxpool",
			"github.com/marmutapp/superbased-observer/internal/cloudserver/seatbilling/paddleapi",
		},
		Reason: "centralbilling is a signed HTTP client of sandhold-billing; it touches no database and no Paddle API",
	})
}
