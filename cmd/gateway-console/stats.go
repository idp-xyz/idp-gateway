package main

import (
	"context"
	"errors"
	"io/fs"
	"time"

	logfiles "go.idp.xyz/idp-gateway/internal/gatewaylogs/adapters/filestore"
	logs "go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// statsReader 把 gateway-logd 落盘的计数文件、pending.json 与存活标记接成控制台的 ports.Stats。只读文件。
// 与 logReader 一样，它是唯一同时认识 gatewaylogs 与 opsconsole 的地方。
type statsReader struct{}

var _ ports.Stats = statsReader{}

func (statsReader) HistogramEdgesMS() []int64 { return append([]int64(nil), logs.HistEdgesMS...) }

func (statsReader) Alive(root string) (domain.AliveInfo, error) {
	var a logs.Alive
	if err := logfiles.ReadAux(root, "alive.json", &a); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return domain.AliveInfo{}, nil
		}
		return domain.AliveInfo{}, err
	}
	at, err := time.Parse(time.RFC3339Nano, a.At)
	if err != nil {
		return domain.AliveInfo{}, errors.New("the alive marker has no readable time")
	}
	info := domain.AliveInfo{Present: true, At: at}
	info.Started, _ = time.Parse(time.RFC3339Nano, a.Started)
	return info, nil
}

func backendCells(in []logs.BackendAgg) []domain.BackendCell {
	out := make([]domain.BackendCell, 0, len(in))
	for _, b := range in {
		out = append(out, domain.BackendCell{Backend: b.Backend, NoBackend: b.NoBackend, N: b.N, Classes: b.Classes, E5xx: b.Gateway5xx, Reasons: b.Reasons, Hist: b.Hist})
	}
	return out
}

func callerCell(c logs.CallerAgg) domain.CallerCell {
	return domain.CallerCell{ID: c.ID, Subject: c.Subject, N: c.N, Denied: c.Denied, E5xx: c.E5xx}
}

func routeCell(r logs.RouteAgg) domain.RouteCell {
	return domain.RouteCell{Route: r.Route, Backend: r.Backend, N: r.N, Classes: r.Classes, E5xx: r.Gateway5xx, Hist: r.Hist}
}

func minuteCell(l logs.StatsLine, settled bool) (domain.MinuteCell, bool) {
	t, err := time.Parse(logs.MinuteLayout, l.At)
	if err != nil {
		return domain.MinuteCell{}, false
	}
	return domain.MinuteCell{Minute: t.UTC(), ListenedMS: l.Listened, Settled: settled, Backends: backendCells(l.Backends)}, true
}

func hourCell(l logs.StatsLine, settled bool) (domain.HourCell, bool) {
	t, err := time.Parse(logs.HourLayout, l.At)
	if err != nil {
		return domain.HourCell{}, false
	}
	h := domain.HourCell{Hour: t.UTC(), Settled: settled, Merged: l.Merged, RoutesMerged: l.RoutesMerged, RoutesUnknown: !l.HasRoutes()}
	for _, c := range l.Callers {
		h.Callers = append(h.Callers, callerCell(c))
	}
	if l.Other != nil {
		o := callerCell(*l.Other)
		h.Other = &o
	}
	for _, r := range l.Routes {
		h.Routes = append(h.Routes, routeCell(r))
	}
	if l.RoutesOther != nil {
		o := routeCell(*l.RoutesOther)
		h.RoutesOther = &o
	}
	return h, true
}

// Read 读 [from, to) 的分钟格子与覆盖它的小时表。落盘的格子（计数文件里）算数；还没落盘的从 pending.json 补，标成还会变。
// 同一个格子在文件里出现两次（重算过）时后一个算数。
func (statsReader) Read(ctx context.Context, pool domain.Pool, from, to time.Time) (domain.PoolStats, error) {
	out := domain.PoolStats{Pool: pool}
	root := pool.LogRoot
	minutes := map[time.Time]domain.MinuteCell{}
	hours := map[time.Time]domain.HourCell{}
	read := map[string]bool{}
	var dataUntil time.Time
	take := func(day string) error {
		if read[day] {
			return nil
		}
		read[day] = true
		sd, err := logfiles.ReadStats(root, pool.Name, day)
		if err != nil {
			return err
		}
		for _, l := range sd.Lines {
			switch l.Kind {
			case logs.StatsMinute:
				if c, ok := minuteCell(l, true); ok {
					if end := c.Minute.Add(time.Minute); end.After(dataUntil) {
						dataUntil = end
					}
					if !c.Minute.Before(from) && c.Minute.Before(to) {
						minutes[c.Minute] = c
					}
				}
			case logs.StatsHour:
				if h, ok := hourCell(l, true); ok && h.Hour.Add(time.Hour).After(from) && h.Hour.Before(to) {
					hours[h.Hour] = h
				}
			}
		}
		return nil
	}
	first := from.UTC().Truncate(24 * time.Hour)
	for d := first; d.Before(to); d = d.AddDate(0, 0, 1) {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if err := take(d.Format("2006-01-02")); err != nil {
			return out, err
		}
	}
	// 数据到哪里：最新的计数文件里最后一个分钟（范围之外也算）。
	if latest, ok := logfiles.LatestStatsDay(root, pool.Name); ok {
		if err := take(latest); err != nil {
			return out, err
		}
	}
	if !dataUntil.IsZero() {
		out.DataUntil = &dataUntil
		out.SettledUntil = &dataUntil
	}
	var pending logs.Pending
	if err := logfiles.ReadAux(root, "pending.json", &pending); err == nil {
		if at, err := time.Parse(time.RFC3339Nano, pending.ComputedAt); err == nil {
			out.ComputedAt = &at
		}
		if su, err := time.Parse(time.RFC3339, pending.SettledUntil); err == nil && (out.SettledUntil == nil || su.After(*out.SettledUntil)) {
			out.SettledUntil = &su
		}
		pp := pending.Pools[pool.Name]
		for _, l := range pp.Minutes {
			if c, ok := minuteCell(l, false); ok && !c.Minute.Before(from) && c.Minute.Before(to) {
				if _, persisted := minutes[c.Minute]; !persisted {
					minutes[c.Minute] = c
				}
			}
		}
		for _, l := range pp.Hours {
			if h, ok := hourCell(l, false); ok && h.Hour.Add(time.Hour).After(from) && h.Hour.Before(to) {
				if _, persisted := hours[h.Hour]; !persisted {
					hours[h.Hour] = h
				}
			}
		}
	}
	for _, c := range minutes {
		out.Minutes = append(out.Minutes, c)
	}
	for _, h := range hours {
		out.Hours = append(out.Hours, h)
	}
	var alive logs.Alive
	if err := logfiles.ReadAux(root, "alive.json", &alive); err == nil {
		out.Alive.Present = true
		out.Alive.At, _ = time.Parse(time.RFC3339Nano, alive.At)
		out.Alive.Started, _ = time.Parse(time.RFC3339Nano, alive.Started)
		if t, err := time.Parse(time.RFC3339Nano, alive.LastLine[pool.Name]); err == nil {
			out.LastLineAt = &t
		}
	}
	return out, nil
}
