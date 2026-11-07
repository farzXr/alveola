// Package grpcclient — порт Telemetry Aggregation вызовами gRPC (R2.5.3):
// реализация для Gateway и планировщика, когда сервис агрегации выделен.
package grpcclient

import (
	"context"
	"errors"
	"fmt"
	"io"

	"google.golang.org/grpc"

	v1 "alveola/gen/alveola/aggregation/v1"
	commonv1 "alveola/gen/alveola/common/v1"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
	"alveola/internal/telemetry/aggregation/adapter/grpcin"
	"alveola/internal/telemetry/aggregation/port"
)

var _ port.TelemetryAggregation = (*Client)(nil)

// Client — порт поверх соединения с сервисом агрегации.
type Client struct {
	rpc v1.TelemetryAggregationServiceClient
}

// New — клиент поверх готового соединения.
func New(conn grpc.ClientConnInterface) *Client {
	return &Client{rpc: v1.NewTelemetryAggregationServiceClient(conn)}
}

// Dial — соединение и клиент. Повторяются чтения и идемпотентные шаги
// планировщика (UpdateRetention, PurgeTenantData); выгрузку повторяет
// шаг саги целиком: принятые части уже ушли в архив.
func Dial(addr string, cfg config.GRPC) (*Client, func(), error) {
	conn, err := grpcx.Dial(addr, cfg, v1.TelemetryAggregationService_ServiceDesc.ServiceName,
		"GetLatestReadings", "GetHistory", "UpdateRetention", "PurgeTenantData")
	if err != nil {
		return nil, nil, fmt.Errorf("соединение с Telemetry Aggregation: %w", err)
	}
	return New(conn), func() {
		_ = conn.Close() //nolint:errcheck // остановка процесса: вызовы завершены, ошибку некому обработать
	}, nil
}

// GetLatestReadings — порт.
func (c *Client) GetLatestReadings(ctx context.Context, r port.GetLatestReadingsRequest) (port.GetLatestReadingsResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetLatestReadingsRequest) *v1.GetLatestReadingsRequest {
		return &v1.GetLatestReadingsRequest{TenantId: grpcx.IDString(r.TenantID), DeviceIds: grpcx.IDStrings(r.DeviceIDs),
			SiteFilter: &commonv1.SiteFilter{SiteIds: grpcx.IDStrings(r.SiteFilter.SiteIDs),
				IncludeUnassigned: r.SiteFilter.IncludeUnassigned}}
	}, c.rpc.GetLatestReadings, decLatest)
}

// GetHistory — порт.
func (c *Client) GetHistory(ctx context.Context, r port.GetHistoryRequest) (port.GetHistoryResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetHistoryRequest) *v1.GetHistoryRequest {
		return &v1.GetHistoryRequest{TenantId: grpcx.IDString(r.TenantID), DeviceId: grpcx.IDString(r.DeviceID),
			Range: grpcx.TimeRange(r.Range.From, r.Range.To), Resolution: grpcin.Resolutions.Wire(r.Resolution),
			MaxPoints: r.MaxPoints}
	}, c.rpc.GetHistory, decHistory)
}

// UpdateRetention — порт.
func (c *Client) UpdateRetention(ctx context.Context, r port.UpdateRetentionRequest) (port.UpdateRetentionResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.UpdateRetentionRequest) *v1.UpdateRetentionRequest {
		return &v1.UpdateRetentionRequest{TenantId: grpcx.IDString(r.TenantID), RetentionDays: r.RetentionDays}
	}, c.rpc.UpdateRetention, func(in *v1.UpdateRetentionResponse) (port.UpdateRetentionResponse, error) {
		return port.UpdateRetentionResponse{AffectedRows: in.GetAffectedRows(),
			MaterializationStarted: in.GetMaterializationStarted()}, nil
	})
}

// PurgeTenantData — порт.
func (c *Client) PurgeTenantData(ctx context.Context, r port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.PurgeTenantDataRequest) *v1.PurgeTenantDataRequest {
		return &v1.PurgeTenantDataRequest{TenantId: grpcx.IDString(r.TenantID), DataRequestId: grpcx.IDString(r.DataRequestID)}
	}, c.rpc.PurgeTenantData, func(in *v1.PurgeTenantDataResponse) (port.PurgeTenantDataResponse, error) {
		return port.PurgeTenantDataResponse{DeletedReadings: in.GetDeletedReadings(), DeletedHourly: in.GetDeletedHourly(),
			DeletedDaily: in.GetDeletedDaily(), AlreadyPurged: in.GetAlreadyPurged()}, nil
	})
}

// ExportHistory — порт: части data потока записываются в w по порядку;
// поток без завершающего result — ошибка Unavailable (обрыв), а не
// успешная выгрузка с усечённым CSV.
func (c *Client) ExportHistory(ctx context.Context, r port.ExportHistoryRequest, w io.Writer) (port.ExportHistoryResponse, error) {
	ctx, cancel := context.WithCancel(grpcx.WithTenant(ctx, r.TenantID))
	defer cancel()
	stream, err := c.rpc.ExportHistory(ctx, &v1.ExportHistoryRequest{TenantId: grpcx.IDString(r.TenantID),
		DeviceIds: grpcx.IDStrings(r.DeviceIDs), Range: grpcx.TimeRange(r.Range.From, r.Range.To),
		Resolution: grpcin.Resolutions.Wire(r.Resolution), DataRequestId: grpcx.IDString(r.DataRequestID)})
	if err != nil {
		return port.ExportHistoryResponse{}, grpcx.RecvError(err)
	}
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return port.ExportHistoryResponse{}, apperr.Wrap(apperr.Unavailable,
				errors.New("поток выгрузки завершён без итога"))
		}
		if err != nil {
			return port.ExportHistoryResponse{}, grpcx.RecvError(err)
		}
		switch m := msg.GetChunk().(type) {
		case *v1.ExportHistoryResponse_Data:
			if _, err := w.Write(m.Data); err != nil {
				return port.ExportHistoryResponse{}, fmt.Errorf("запись выгрузки: %w", err)
			}
		case *v1.ExportHistoryResponse_Result:
			return port.ExportHistoryResponse{RowsWritten: m.Result.GetRowsWritten()}, nil
		}
	}
}

func decLatest(in *v1.GetLatestReadingsResponse) (port.GetLatestReadingsResponse, error) {
	out := port.GetLatestReadingsResponse{Items: make([]port.LatestReading, 0, len(in.GetItems()))}
	for _, it := range in.GetItems() {
		lr := port.LatestReading{Room: it.GetRoom(), Point: grpcin.DecRawPoint(it.GetPoint()), Stale: it.GetStale(),
			ActiveAlertCount: it.GetActiveAlertCount()}
		if err := grpcx.ParseIDs(grpcx.IDField{Value: it.GetDeviceId(), Into: &lr.DeviceID},
			grpcx.IDField{Value: it.GetSiteId(), Into: &lr.SiteID}); err != nil {
			return out, err
		}
		out.Items = append(out.Items, lr)
	}
	return out, nil
}

func decHistory(in *v1.GetHistoryResponse) (port.GetHistoryResponse, error) {
	out := port.GetHistoryResponse{Resolution: grpcin.Resolutions.Port(in.GetResolution()),
		AQIFormulaVersions: append(make([]int32, 0, len(in.GetAqiFormulaVersions())), in.GetAqiFormulaVersions()...),
		Comparable:         in.GetComparable(), AvailableFrom: grpcx.Time(in.GetAvailableFrom())}
	if err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID}); err != nil {
		return out, err
	}
	switch p := in.GetPoints().(type) {
	case *v1.GetHistoryResponse_Raw:
		out.Raw = make([]port.RawPoint, 0, len(p.Raw.GetPoints()))
		for _, rp := range p.Raw.GetPoints() {
			out.Raw = append(out.Raw, grpcin.DecRawPoint(rp))
		}
	case *v1.GetHistoryResponse_Aggregated:
		out.Aggregated = make([]port.AggregatePoint, 0, len(p.Aggregated.GetPoints()))
		for _, ap := range p.Aggregated.GetPoints() {
			out.Aggregated = append(out.Aggregated, port.AggregatePoint{BucketStart: grpcx.Time(ap.GetBucketStart()),
				CO2PPM: decValue(ap.GetCo2Ppm()), TemperatureC: decValue(ap.GetTemperatureC()),
				HumidityPct: decValue(ap.GetHumidityPct()), AQI: decValue(ap.GetAqi()), Samples: ap.GetSamples(),
				AQIFormulaVersion: ap.GetAqiFormulaVersion()})
		}
	}
	return out, nil
}

func decValue(v *v1.AggregateValue) port.AggregateValue {
	return port.AggregateValue{Avg: v.GetAvg(), Max: v.GetMax()}
}
