package tracing

import (
	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/tally"
)

// totalsKeys are each kind's attribute names: its count, its milliseconds
// when the kind is timed, its repeats (the same query with the same
// arguments run again, tally.Query) when the kind is a database, and the
// bytes it brought in when they are counted.
var totalsKeys = [tally.NumKinds][4]string{
	tally.Postgres:      {"gs.pg.count", "gs.pg.ms", "gs.pg.repeats", ""},
	tally.Git:           {"gs.git.count", "", "", ""},
	tally.Bucket:        {"gs.bucket.count", "gs.bucket.ms", "", "gs.bucket.bytes_in"},
	tally.BucketRequest: {"gs.bucket.requests", "", "", ""},
}

// TotalsAttributes are t as span attributes, for the request span.
func TotalsAttributes(t *tally.Totals) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, 4*tally.NumKinds)
	for k := range tally.NumKinds {
		out = append(out, attribute.Int64(totalsKeys[k][0], t.Count(k)))
		if totalsKeys[k][1] != "" {
			out = append(out, attribute.Float64(totalsKeys[k][1], float64(t.Time(k))/1e6))
		}
		if totalsKeys[k][2] != "" {
			out = append(out, attribute.Int64(totalsKeys[k][2], t.Repeats(k)))
		}
		if totalsKeys[k][3] != "" {
			out = append(out, attribute.Int64(totalsKeys[k][3], t.Bytes(k)))
		}
	}
	return out
}
