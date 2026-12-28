package telemetry

import (
	"slices"
	"sort"
	"time"
)

// Each cluster keeps its own telemetry, so a view across clusters asks each one the same
// question and merges the answers here. Cursors and page tokens are times and durations,
// not positions in one cluster's data, so the same token reads on in every cluster, and
// the first page of a merge is the first page of all of it together.

// MergeRed adds up request series from several clusters: the same group's requests,
// errors and histograms, step by step. Groups come back busiest first, as RedBy's do.
func MergeRed(sets ...[]RedSeries) []RedSeries {
	if len(sets) == 1 {
		return sets[0]
	}
	groups := map[string]*RedSeries{}
	points := map[string]map[time.Time]*RedPoint{}
	for _, set := range sets {
		for _, s := range set {
			g := groups[s.Key]
			if g == nil {
				g = &RedSeries{Key: s.Key}
				groups[s.Key], points[s.Key] = g, map[time.Time]*RedPoint{}
			}
			g.Requests, g.Errors = g.Requests+s.Requests, g.Errors+s.Errors
			g.hist.add(s.hist.bounds, s.hist.buckets)
			for _, p := range s.Points {
				q := points[s.Key][p.T]
				if q == nil {
					q = &RedPoint{T: p.T}
					points[s.Key][p.T] = q
				}
				q.Requests, q.Errors = q.Requests+p.Requests, q.Errors+p.Errors
				q.hist.add(p.hist.bounds, p.hist.buckets)
			}
		}
	}
	out := make([]RedSeries, 0, len(groups))
	for key, g := range groups {
		g.finish()
		for _, p := range points[key] {
			p.finish()
			g.Points = append(g.Points, *p)
		}
		sort.Slice(g.Points, func(i, j int) bool { return g.Points[i].T.Before(g.Points[j].T) })
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Requests != out[j].Requests {
			return out[i].Requests > out[j].Requests
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// MergeUsage adds up usage from several clusters, step by step. A mean per instance can't be
// worked out from other means, so a merge of several leaves it out.
func MergeUsage(sets ...[]UsagePoint) []UsagePoint {
	if len(sets) == 1 {
		return sets[0]
	}
	add := func(to **float64, v *float64) {
		if v == nil {
			return
		}
		sum := *v
		if *to != nil {
			sum += **to
		}
		*to = &sum
	}
	peak := func(to **float64, v *float64) {
		if v != nil && (*to == nil || *v > **to) {
			*to = v
		}
	}
	points := map[time.Time]*UsagePoint{}
	for _, set := range sets {
		for _, p := range set {
			q := points[p.T]
			if q == nil {
				q = &UsagePoint{T: p.T}
				points[p.T] = q
			}
			add(&q.CPUTotal, p.CPUTotal)
			add(&q.MemoryTotal, p.MemoryTotal)
			add(&q.NetworkIn, p.NetworkIn)
			add(&q.NetworkOut, p.NetworkOut)
			peak(&q.CPUMax, p.CPUMax)
			peak(&q.MemoryMax, p.MemoryMax)
		}
	}
	out := make([]UsagePoint, 0, len(points))
	for _, p := range points {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].T.Before(out[j].T) })
	return out
}

// LogPage is one cluster's answer to a log search.
type LogPage struct {
	Lines []LogLine
	More  bool
}

// MergeLogs keeps the first limit lines of several clusters' pages, in the order Logs
// returns them: newest first, or oldest first when reading on with After. More remain
// when any cluster had more, or when the merge had to leave lines out.
func MergeLogs(limit int, after bool, pages ...LogPage) ([]LogLine, bool) {
	lines := []LogLine{}
	more := false
	for _, p := range pages {
		lines = append(lines, p.Lines...)
		more = more || p.More
	}
	sort.SliceStable(lines, func(i, j int) bool {
		if after {
			return lines[i].Time.Before(lines[j].Time)
		}
		return lines[i].Time.After(lines[j].Time)
	})
	if limit < 1 || limit > 1000 {
		limit = 200
	}
	if len(lines) > limit {
		return lines[:limit], true
	}
	return lines, more
}

// MergeFacets adds up several clusters' facets. Fields are ranked by the best place they
// had in any cluster, since each cluster lists them most common first.
func MergeFacets(facets ...LogFacets) LogFacets {
	out := LogFacets{Levels: map[string]uint64{}, Instances: []string{}, Fields: []string{}}
	rank := map[string]int{}
	for _, f := range facets {
		for level, n := range f.Levels {
			out.Levels[level] += n
		}
		out.Instances = append(out.Instances, f.Instances...)
		for i, field := range f.Fields {
			if r, ok := rank[field]; !ok || i < r {
				rank[field] = i
			}
		}
	}
	slices.Sort(out.Instances)
	out.Instances = slices.Compact(out.Instances)
	if len(out.Instances) > 200 {
		out.Instances = out.Instances[:200]
	}
	for field := range rank {
		out.Fields = append(out.Fields, field)
	}
	sort.Slice(out.Fields, func(i, j int) bool {
		a, b := out.Fields[i], out.Fields[j]
		if rank[a] != rank[b] {
			return rank[a] < rank[b]
		}
		return a < b
	})
	if len(out.Fields) > 60 {
		out.Fields = out.Fields[:60]
	}
	return out
}

// TracePage is one cluster's answer to a list of traces.
type TracePage struct {
	Traces []TraceSummary
	Next   string
}

// MergeTraces keeps the first limit traces of several clusters' pages in a sort's order,
// and the token that reads on past them. A trace that two clusters both served is listed
// once, where it started: its earliest entry.
func MergeTraces(sortBy string, limit int, pages ...TracePage) ([]TraceSummary, string) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	first := map[string]int{}
	traces := []TraceSummary{}
	more := false
	for _, p := range pages {
		more = more || p.Next != ""
		for _, t := range p.Traces {
			if i, ok := first[t.TraceID]; ok {
				if t.Time.Before(traces[i].Time) {
					traces[i] = t
				}
				continue
			}
			first[t.TraceID] = len(traces)
			traces = append(traces, t)
		}
	}
	sort.SliceStable(traces, func(i, j int) bool { return traceBefore(sortBy, traces[i], traces[j]) })
	if len(traces) > limit {
		return traces[:limit], pageToken(sortBy, traces[limit-1])
	}
	if more && len(traces) > 0 {
		return traces, pageToken(sortBy, traces[len(traces)-1])
	}
	return traces, ""
}

// traceBefore says whether a comes before b in a sort, the order tracePage reads in.
func traceBefore(sortBy string, a, b TraceSummary) bool {
	switch sortBy {
	case "slowest":
		if a.nanos != b.nanos {
			return a.nanos > b.nanos
		}
		return a.Time.After(b.Time)
	case "fastest":
		if a.nanos != b.nanos {
			return a.nanos < b.nanos
		}
		return a.Time.Before(b.Time)
	case "oldest":
		return a.Time.Before(b.Time)
	}
	return a.Time.After(b.Time)
}

// MergeSpans puts several clusters' spans of one trace in start order, up to MaxSpans,
// and says whether any were left out.
func MergeSpans(truncated bool, sets ...[]Span) ([]Span, bool) {
	spans := []Span{}
	for _, s := range sets {
		spans = append(spans, s...)
	}
	sort.SliceStable(spans, func(i, j int) bool { return spans[i].StartNs < spans[j].StartNs })
	if len(spans) > MaxSpans {
		return spans[:MaxSpans], true
	}
	return spans, truncated
}
