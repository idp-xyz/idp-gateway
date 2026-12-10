package main

import (
	"context"
	"errors"

	logfiles "go.idp.xyz/idp-gateway/internal/gatewaylogs/adapters/filestore"
	logs "go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// bodiesReader 把 gateway-logd 的 <池>/<日>.bodies.jsonl 接成控制台的 ports.Bodies（与 logReader 一样，胶水在 cmd 里）。
type bodiesReader struct{}

var _ ports.Bodies = bodiesReader{}

func (bodiesReader) Find(ctx context.Context, key domain.BodiesKey) (domain.StoredBodies, error) {
	line, err := logfiles.FindBodies(ctx, key.Pool.LogRoot, key.Pool.Name, key.Ts, key.ReqID)
	switch {
	case err == nil:
	case errors.Is(err, logfiles.ErrBodiesFileMissing):
		return domain.StoredBodies{}, domain.ErrBodiesFileMissing
	case errors.Is(err, logfiles.ErrBodiesNotFound):
		return domain.StoredBodies{}, domain.ErrBodiesNotInFile
	default:
		return domain.StoredBodies{}, errors.Join(domain.ErrBodiesUnreadable, err)
	}
	return domain.StoredBodies{ReqID: line.ReqID, Ts: line.Ts, Req: storedSide(line.Req), Resp: storedSide(line.Resp)}, nil
}

func storedSide(s logs.BodySide) domain.StoredSide {
	masked := make([]domain.MaskedHeader, 0, len(s.Masked))
	for _, m := range s.Masked {
		masked = append(masked, domain.MaskedHeader{Name: m.Name, Value: m.Value})
	}
	return domain.StoredSide{HeadersState: s.HeadersState, Headers: s.Headers, Masked: masked, BodyState: s.BodyState, Body: s.Body,
		BodySize: s.BodySize, BodyTrunc: s.BodyTrunc, Why: s.Why}
}
