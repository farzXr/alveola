// Package grpcin — входящий gRPC-адаптер Telemetry Aggregation (R2.5.3):
// alveola.aggregation.v1.TelemetryAggregationService поверх порта модуля.
// Пересчёт агрегатов (RecalculateAggregates) в порте не объявлен и
// остаётся UNIMPLEMENTED.
package grpcin

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/grpc"

	v1 "alveola/gen/alveola/aggregation/v1"
	commonv1 "alveola/gen/alveola/common/v1"
	"alveola/internal/platform/grpcx"
	"alveola/internal/telemetry/aggregation/port"
)

// ExportChunk — наибольшая часть CSV в одном сообщении потока
// ExportHistory: много меньше предела сообщения gRPC (4 МиБ).
const ExportChunk = 64 << 10

// Server — реализация контракта поверх порта.
type Server struct {
	v1.UnimplementedTelemetryAggregationServiceServer

	agg port.TelemetryAggregation
}

// New собирает сервер.
func New(agg port.TelemetryAggregation) *Server { return &Server{agg: agg} }

// Register регистрирует сервер в общем gRPC-сервере процесса.
func (s *Server) Register(r grpc.ServiceRegistrar) {
	v1.RegisterTelemetryAggregationServiceServer(r, s)
}

// GetLatestReadings — RPC.
func (s *Server) GetLatestReadings(ctx context.Context, in *v1.GetLatestReadingsRequest) (*v1.GetLatestReadingsResponse, error) {
	return grpcx.Handle(ctx, in, decLatest, func(r port.GetLatestReadingsRequest) uuid.UUID { return r.TenantID },
		s.agg.GetLatestReadings, encLatest)
}

// GetHistory — RPC.
func (s *Server) GetHistory(ctx context.Context, in *v1.GetHistoryRequest) (*v1.GetHistoryResponse, error) {
	return grpcx.Handle(ctx, in, decHistory, func(r port.GetHistoryRequest) uuid.UUID { return r.TenantID },
		s.agg.GetHistory, encHistory)
}

// UpdateRetention — RPC.
func (s *Server) UpdateRetention(ctx context.Context, in *v1.UpdateRetentionRequest) (*v1.UpdateRetentionResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.UpdateRetentionRequest) (port.UpdateRetentionRequest, error) {
		out := port.UpdateRetentionRequest{RetentionDays: in.GetRetentionDays()}
		return out, grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
	}, func(r port.UpdateRetentionRequest) uuid.UUID { return r.TenantID }, s.agg.UpdateRetention,
		func(r port.UpdateRetentionResponse) *v1.UpdateRetentionResponse {
			return &v1.UpdateRetentionResponse{AffectedRows: r.AffectedRows, MaterializationStarted: r.MaterializationStarted}
		})
}

// PurgeTenantData — RPC.
func (s *Server) PurgeTenantData(ctx context.Context, in *v1.PurgeTenantDataRequest) (*v1.PurgeTenantDataResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.PurgeTenantDataRequest) (port.PurgeTenantDataRequest, error) {
		var out port.PurgeTenantDataRequest
		return out, grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetDataRequestId(), Into: &out.DataRequestID})
	}, func(r port.PurgeTenantDataRequest) uuid.UUID { return r.TenantID }, s.agg.PurgeTenantData,
		func(r port.PurgeTenantDataResponse) *v1.PurgeTenantDataResponse {
			return &v1.PurgeTenantDataResponse{DeletedReadings: r.DeletedReadings, DeletedHourly: r.DeletedHourly,
				DeletedDaily: r.DeletedDaily, AlreadyPurged: r.AlreadyPurged}
		})
}

// ExportHistory — RPC: CSV порта уходит частями data не больше
// ExportChunk, поток завершает result с числом строк. Ошибка порта после
// отправленных частей завершает поток статусом: клиент отбрасывает
// принятое (архив не дописывается).
func (s *Server) ExportHistory(in *v1.ExportHistoryRequest, stream grpc.ServerStreamingServer[v1.ExportHistoryResponse]) error {
	ctx := stream.Context()
	req, err := DecExport(in)
	if err != nil {
		return err
	}
	if err := grpcx.CheckTenant(ctx, req.TenantID); err != nil {
		return err
	}
	w := &chunkWriter{send: func(b []byte) error {
		return stream.Send(&v1.ExportHistoryResponse{Chunk: &v1.ExportHistoryResponse_Data{Data: b}})
	}, buf: make([]byte, 0, ExportChunk)}
	resp, err := s.agg.ExportHistory(ctx, req, w)
	if err != nil {
		return err
	}
	if err := w.flush(); err != nil {
		return err
	}
	return stream.Send(&v1.ExportHistoryResponse{Chunk: &v1.ExportHistoryResponse_Result{
		Result: &v1.ExportResult{RowsWritten: resp.RowsWritten}}})
}

// chunkWriter копит запись порта и отправляет её частями по ExportChunk.
// Send сериализует сообщение до возврата, поэтому буфер переиспользуется.
type chunkWriter struct {
	send func([]byte) error
	buf  []byte
}

func (w *chunkWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		k := min(ExportChunk-len(w.buf), len(p))
		w.buf = append(w.buf, p[:k]...)
		p = p[k:]
		if len(w.buf) == ExportChunk {
			if err := w.flush(); err != nil {
				return n - len(p), err
			}
		}
	}
	return n, nil
}

func (w *chunkWriter) flush() error {
	if len(w.buf) == 0 {
		return nil
	}
	err := w.send(w.buf)
	w.buf = w.buf[:0]
	return err
}

func decLatest(in *v1.GetLatestReadingsRequest) (port.GetLatestReadingsRequest, error) {
	out := port.GetLatestReadingsRequest{SiteFilter: port.SiteFilter{IncludeUnassigned: in.GetSiteFilter().GetIncludeUnassigned()}}
	if err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID}); err != nil {
		return out, err
	}
	var err error
	if out.DeviceIDs, err = parseIDList(in.GetDeviceIds()); err != nil {
		return out, err
	}
	out.SiteFilter.SiteIDs, err = parseIDList(in.GetSiteFilter().GetSiteIds())
	return out, err
}

func encLatest(r port.GetLatestReadingsResponse) *v1.GetLatestReadingsResponse {
	out := &v1.GetLatestReadingsResponse{Items: make([]*v1.LatestReading, 0, len(r.Items))}
	for i := range r.Items {
		it := &r.Items[i]
		out.Items = append(out.Items, &v1.LatestReading{DeviceId: grpcx.IDString(it.DeviceID),
			SiteId: grpcx.IDString(it.SiteID), Room: it.Room, Point: EncRawPoint(it.Point), Stale: it.Stale,
			ActiveAlertCount: it.ActiveAlertCount})
	}
	return out
}

func decHistory(in *v1.GetHistoryRequest) (port.GetHistoryRequest, error) {
	out := port.GetHistoryRequest{Resolution: Resolutions.Port(in.GetResolution()), MaxPoints: in.GetMaxPoints()}
	if err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID}); err != nil {
		return out, err
	}
	var err error
	out.Range.From, out.Range.To, err = grpcx.ParseTimeRange(in.GetRange())
	return out, err
}

func encHistory(r port.GetHistoryResponse) *v1.GetHistoryResponse {
	out := &v1.GetHistoryResponse{DeviceId: grpcx.IDString(r.DeviceID), Resolution: Resolutions.Wire(r.Resolution),
		AqiFormulaVersions: r.AQIFormulaVersions, Comparable: r.Comparable, AvailableFrom: grpcx.Timestamp(r.AvailableFrom)}
	if r.Resolution == port.ResolutionRaw {
		pts := make([]*v1.RawPoint, 0, len(r.Raw))
		for _, p := range r.Raw {
			pts = append(pts, EncRawPoint(p))
		}
		out.Points = &v1.GetHistoryResponse_Raw{Raw: &v1.RawPointList{Points: pts}}
		return out
	}
	pts := make([]*v1.AggregatePoint, 0, len(r.Aggregated))
	for i := range r.Aggregated {
		p := &r.Aggregated[i]
		pts = append(pts, &v1.AggregatePoint{BucketStart: grpcx.Timestamp(p.BucketStart), Co2Ppm: encValue(p.CO2PPM),
			TemperatureC: encValue(p.TemperatureC), HumidityPct: encValue(p.HumidityPct), Aqi: encValue(p.AQI),
			Samples: p.Samples, AqiFormulaVersion: p.AQIFormulaVersion})
	}
	out.Points = &v1.GetHistoryResponse_Aggregated{Aggregated: &v1.AggregatePointList{Points: pts}}
	return out
}

// DecExport — запрос выгрузки в типах порта (общий с тестом клиента).
func DecExport(in *v1.ExportHistoryRequest) (port.ExportHistoryRequest, error) {
	out := port.ExportHistoryRequest{Resolution: Resolutions.Port(in.GetResolution())}
	if err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: in.GetDataRequestId(), Into: &out.DataRequestID}); err != nil {
		return out, err
	}
	var err error
	if out.DeviceIDs, err = parseIDList(in.GetDeviceIds()); err != nil {
		return out, err
	}
	out.Range.From, out.Range.To, err = grpcx.ParseTimeRange(in.GetRange())
	return out, err
}

// EncRawPoint — точка сырого показания.
func EncRawPoint(p port.RawPoint) *v1.RawPoint {
	return &v1.RawPoint{ObservedAt: grpcx.Timestamp(p.ObservedAt), Co2Ppm: p.CO2PPM, TemperatureC: p.TemperatureC,
		HumidityPct: p.HumidityPct, Aqi: p.AQI, AqiDominantMetric: Metrics.Wire(p.AQIDominantMetric),
		AqiFormulaVersion: p.AQIFormulaVersion}
}

// DecRawPoint — пара EncRawPoint.
func DecRawPoint(p *v1.RawPoint) port.RawPoint {
	return port.RawPoint{ObservedAt: grpcx.Time(p.GetObservedAt()), CO2PPM: p.GetCo2Ppm(),
		TemperatureC: p.GetTemperatureC(), HumidityPct: p.GetHumidityPct(), AQI: p.GetAqi(),
		AQIDominantMetric: Metrics.Port(p.GetAqiDominantMetric()), AQIFormulaVersion: p.GetAqiFormulaVersion()}
}

func encValue(v port.AggregateValue) *v1.AggregateValue {
	return &v1.AggregateValue{Avg: v.Avg, Max: v.Max}
}

func parseIDList(ss []string) ([]uuid.UUID, error) {
	if len(ss) == 0 {
		return nil, nil
	}
	out := make([]uuid.UUID, 0, len(ss))
	for _, s := range ss {
		id, err := grpcx.ParseID(s)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

// Перечисления контракта, общие с клиентом (grpcclient). Неизвестная
// метрика порта (UNKNOWN) и пустое значение — METRIC_UNSPECIFIED.
var (
	Resolutions = grpcx.NewEnum(map[port.Resolution]v1.Resolution{
		port.ResolutionRaw:  v1.Resolution_RESOLUTION_RAW,
		port.ResolutionHour: v1.Resolution_RESOLUTION_HOUR,
		port.ResolutionDay:  v1.Resolution_RESOLUTION_DAY,
	})
	Metrics = grpcx.NewEnum(map[port.Metric]commonv1.Metric{
		port.MetricUnknown:      commonv1.Metric_METRIC_UNSPECIFIED,
		port.MetricCO2PPM:       commonv1.Metric_METRIC_CO2_PPM,
		port.MetricTemperatureC: commonv1.Metric_METRIC_TEMPERATURE_C,
		port.MetricHumidityPct:  commonv1.Metric_METRIC_HUMIDITY_PCT,
	})
)
