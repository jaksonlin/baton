package private

import (
	"context"
	"sort"
	"time"

	"baton/internal/rpc"
	"baton/internal/store"
)

// MergeTasks merges two local private tasks strictly inside ~/.baton/private.db (zero remote writes).
func (b *Backend) MergeTasks(ctx context.Context, req rpc.TaskMergeRequest) (rpc.TaskMergeResponse, error) {
	merged, err := b.local.MergeTasks(ctx, req.SourceID, req.TargetID, time.Now().UTC())
	return rpc.TaskMergeResponse{Task: merged}, err
}

func mergeProjectRollups(local, remote []store.ProjectRollup) []store.ProjectRollup {
	byProj := make(map[string]store.ProjectRollup, len(local)+len(remote))
	devSets := make(map[string]map[string]struct{})
	srcSets := make(map[string]map[string]struct{})

	ingest := func(items []store.ProjectRollup) {
		for _, r := range items {
			cur := byProj[r.Project]
			cur.Project = r.Project
			cur.ActiveTasks += r.ActiveTasks
			cur.TotalTasks += r.TotalTasks
			cur.CheckpointCount += r.CheckpointCount
			cur.ActiveMemories += r.ActiveMemories
			cur.SupersededMemories += r.SupersededMemories
			cur.RetractedMemories += r.RetractedMemories
			cur.TotalTurns += r.TotalTurns
			cur.UndigestedTurns += r.UndigestedTurns
			if r.LastActivityAt > cur.LastActivityAt {
				cur.LastActivityAt = r.LastActivityAt
			}
			byProj[r.Project] = cur

			ds := devSets[r.Project]
			if ds == nil {
				ds = make(map[string]struct{})
				devSets[r.Project] = ds
			}
			for _, d := range r.Devices {
				if d != "" {
					ds[d] = struct{}{}
				}
			}
			ss := srcSets[r.Project]
			if ss == nil {
				ss = make(map[string]struct{})
				srcSets[r.Project] = ss
			}
			for _, s := range r.Sources {
				if s != "" {
					ss[s] = struct{}{}
				}
			}
		}
	}

	ingest(local)
	ingest(remote)

	out := make([]store.ProjectRollup, 0, len(byProj))
	for proj, r := range byProj {
		r.Devices = mapKeysSorted(devSets[proj])
		r.Sources = mapKeysSorted(srcSets[proj])
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastActivityAt != out[j].LastActivityAt {
			return out[i].LastActivityAt > out[j].LastActivityAt
		}
		if out[i].ActiveTasks != out[j].ActiveTasks {
			return out[i].ActiveTasks > out[j].ActiveTasks
		}
		return out[i].Project < out[j].Project
	})
	return out
}

func mergeTaskMetrics(local, remote map[string]store.TaskMetrics) map[string]store.TaskMetrics {
	out := make(map[string]store.TaskMetrics, len(local)+len(remote))
	for k, v := range remote {
		out[k] = v
	}
	for k, v := range local {
		out[k] = v
	}
	return out
}

func mapKeysSorted(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
