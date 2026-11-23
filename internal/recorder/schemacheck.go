package recorder

import (
	"errors"
	"fmt"
	"strings"

	"github.com/go-sql-driver/mysql"
)

const loggerAutoRepairs = "homeassistant.components.recorder.auto_repairs.schema"

// utf8Name is UTF8_NAME: it needs 4-byte UTF-8.
const utf8Name = "𓆚𓃗"

// preciseNumber is PRECISE_NUMBER: a 32-bit float cannot hold it.
const preciseNumber = 1.000000000000001

// schemaProbe is one of the checks of _find_schema_errors: a row inserted
// and rolled back (on MySQL that uses up an auto-increment id, which is
// why hago runs them too).
type schemaProbe struct {
	table string
	// utf8 is the column given utf8Name; else the DOUBLE_TYPE columns
	// get preciseNumber.
	utf8   string
	double []string
	// zero are NOT NULL columns whose model default (0) SQLAlchemy
	// inserts.
	zero []string
}

// schemaProbes are statistics', states' and events' validate_db_schema,
// in _find_schema_errors' order.
var schemaProbes = []schemaProbe{
	{table: "statistics_meta", utf8: "statistic_id", zero: []string{"mean_type"}},
	{table: "statistics", double: []string{"mean", "mean_weight", "min", "max", "state", "sum"}},
	{table: "statistics_short_term", double: []string{"mean", "mean_weight", "min", "max", "state", "sum"}},
	{table: "states", utf8: "state"},
	{table: "state_attributes", utf8: "shared_attrs"},
	{table: "states"},
	{table: "event_data", utf8: "shared_data"},
	{table: "events"},
}

// findSchemaErrors is _find_schema_errors on MySQL: the probe rows, an
// error logged for a column that loses precision.
//
// shortcut: the collation checks are not run and no error is repaired
// (HA's correct_db_schema); a failed probe is logged as HA does.
func (r *Recorder) findSchemaErrors() {
	if r.d.name() != "mysql" {
		return
	}
	for _, p := range schemaProbes {
		if err := r.probe(p); err != nil {
			r.log.Error("Error when validating DB schema", "logger", loggerAutoRepairs, "error", err)
		}
	}
}

func (r *Recorder) probe(p schemaProbe) error {
	tx, err := r.db.BeginTx(r.ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	switch {
	case p.utf8 != "":
		cols, vals := p.utf8, "?"
		for _, c := range p.zero {
			cols, vals = cols+", "+c, vals+", 0"
		}
		_, err := tx.ExecContext(r.ctx, "INSERT INTO "+p.table+" ("+cols+") VALUES ("+vals+")", utf8Name)
		var me *mysql.MySQLError
		if errors.As(err, &me) && me.Number == 1366 {
			r.log.Debug(fmt.Sprintf("Database %s statistics_meta does not support 4-byte UTF-8", p.table),
				"logger", loggerAutoRepairs)
			return nil
		}
		return err
	case len(p.double) == 0:
		_, err := tx.ExecContext(r.ctx, "INSERT INTO "+p.table+" () VALUES ()")
		return err
	}
	args := make([]any, len(p.double))
	for i := range args {
		args[i] = preciseNumber
	}
	res, err := tx.ExecContext(r.ctx, "INSERT INTO "+p.table+" ("+strings.Join(p.double, ", ")+") VALUES ("+
		placeholders(len(p.double))+")", args...)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	vals := make([]any, len(p.double))
	got := make([]float64, len(p.double))
	for i := range vals {
		vals[i] = &got[i]
	}
	if err := tx.QueryRowContext(r.ctx, "SELECT "+strings.Join(p.double, ", ")+" FROM "+p.table+" WHERE id = ?", id).
		Scan(vals...); err != nil {
		return err
	}
	for i, c := range p.double {
		if got[i] != preciseNumber {
			r.log.Error(fmt.Sprintf("Column %s in database table %s does not support double precision (stored=%v != "+
				"expected=%v)", c, p.table, got[i], preciseNumber), "logger", loggerAutoRepairs)
		}
	}
	return nil
}
