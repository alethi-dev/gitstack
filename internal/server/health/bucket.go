package health

// StorageBucket is one reading of this server's traffic to the storage
// core's bucket since it started (objstore.Traffic): its HTTP requests in
// the two classes the provider bills, and the body bytes each way. Every
// figure is cumulative and this server's own; the event carries each
// with its delta since the last event, so a day's sum over servers is
// what the provider's dashboard shows.
type StorageBucket struct {
	// ClassATotal counts the PUT, POST, COPY and LIST requests; ClassBTotal
	// the GETs, HEADs, deletes and the rest.
	ClassATotal uint64
	ClassBTotal uint64
	// BytesInTotal is the response body bytes read (downloads), and
	// BytesOutTotal the request body bytes sent (uploads).
	BytesInTotal  uint64
	BytesOutTotal uint64
}

// bucketDelta is the increments of b over prev, each floored at 0 when
// a restart reset the counters.
func (b StorageBucket) bucketDelta(prev StorageBucket) StorageBucket {
	return StorageBucket{
		ClassATotal:   monotonicDelta(b.ClassATotal, prev.ClassATotal),
		ClassBTotal:   monotonicDelta(b.ClassBTotal, prev.ClassBTotal),
		BytesInTotal:  monotonicDelta(b.BytesInTotal, prev.BytesInTotal),
		BytesOutTotal: monotonicDelta(b.BytesOutTotal, prev.BytesOutTotal),
	}
}

// bucketProperties renders the reading and its deltas as
// storage_bucket_* properties.
func (b StorageBucket) bucketProperties(d Delta) map[string]any {
	return map[string]any{
		"storage_bucket_class_a_total":   b.ClassATotal,
		"storage_bucket_class_a_delta":   d.StorageBucket.ClassATotal,
		"storage_bucket_class_b_total":   b.ClassBTotal,
		"storage_bucket_class_b_delta":   d.StorageBucket.ClassBTotal,
		"storage_bucket_bytes_in_total":  b.BytesInTotal,
		"storage_bucket_bytes_in_delta":  d.StorageBucket.BytesInTotal,
		"storage_bucket_bytes_out_total": b.BytesOutTotal,
		"storage_bucket_bytes_out_delta": d.StorageBucket.BytesOutTotal,
	}
}
