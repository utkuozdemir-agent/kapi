package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/routers"
	middleware "github.com/oapi-codegen/nethttp-middleware"

	"github.com/utkuozdemir/kapi/api"
	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

const (
	apiPrefix         = "/api/v1"
	maxReservationExt = 24 * time.Hour
	maxAdminBodyBytes = 64 << 10 // 64 KiB
)

// apiError is an error with the HTTP status and code the Control API answers it with.
type apiError struct {
	status int
	code   string
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func badRequest(format string, args ...any) error {
	return &apiError{status: http.StatusBadRequest, code: "invalid_request", msg: fmt.Sprintf(format, args...)}
}

// apiHandler serves the Control API under /api/v1. Every request is validated against the OpenAPI
// document before it reaches the generated router, so handlers only check what the schema cannot express.
func loadAndValidateSpec(name string, raw []byte) (*openapi3.T, error) {
	doc, err := openapi3.NewLoader().LoadFromData(raw)
	if err != nil {
		return nil, fmt.Errorf("load %s spec: %w", name, err)
	}

	if err = doc.Validate(context.Background()); err != nil {
		return nil, fmt.Errorf("validate %s spec: %w", name, err)
	}

	return doc, nil
}

func declaredQueryParams(doc *openapi3.T) map[string]map[string]bool {
	declared := map[string]map[string]bool{}

	for _, item := range doc.Paths.Map() {
		for _, op := range item.Operations() {
			names := map[string]bool{}

			for _, p := range append(item.Parameters, op.Parameters...) {
				if p.Value.In == openapi3.ParameterInQuery {
					names[p.Value.Name] = true
				}
			}

			declared[strings.ToLower(op.OperationID)] = names
		}
	}

	return declared
}

func checkKnownQuery(declared map[string]map[string]bool, operationID string, r *http.Request) error {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return badRequest("invalid query string")
	}

	names := declared[strings.ToLower(operationID)]
	for name := range query {
		if !names[name] {
			return badRequest("unknown query parameter %q", name)
		}
	}

	return nil
}

func strictRequestErrorHandler(w http.ResponseWriter, _ *http.Request, err error) {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds limit")

		return
	}

	writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
}

func wrapValidatedMux(doc *openapi3.T, mux http.Handler) http.Handler {
	validator := middleware.OapiRequestValidatorWithOptions(doc, &middleware.Options{
		SilenceServersWarning: true,
		ErrorHandlerWithOpts: func(
			_ context.Context, err error, w http.ResponseWriter, _ *http.Request, opts middleware.ErrorHandlerOpts,
		) {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				writeAPIError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds limit")

				return
			}

			status := opts.StatusCode
			if errors.Is(err, routers.ErrMethodNotAllowed) { // the middleware reports every route miss as 404
				status = http.StatusMethodNotAllowed
			}

			// kin-openapi appends the schema and the offending value on the following lines.
			msg, _, _ := strings.Cut(err.Error(), "\n")
			writeAPIError(w, status, codeForStatus(status), msg)
		},
	})

	validated := validator(mux)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxAdminBodyBytes)

		// curl -H 'Content-Type: application/json' without -d would otherwise fail to decode an empty body.
		if r.ContentLength == 0 {
			r.Header.Del("Content-Type")
		}

		validated.ServeHTTP(w, r)
	})
}

func (s *Server) apiHandler() (http.Handler, error) {
	doc, err := loadAndValidateSpec("control API", api.Spec)
	if err != nil {
		return nil, err
	}

	// The last middleware runs first, so unknown query parameters are rejected before anything changes.
	strict := api.NewStrictHandlerWithOptions(controlAPI{s: s},
		[]api.StrictMiddlewareFunc{s.logAPIWrite, rejectUnknownQuery(doc)},
		api.StrictHTTPServerOptions{
			RequestErrorHandlerFunc:  strictRequestErrorHandler,
			ResponseErrorHandlerFunc: s.writeAPIErrorFor,
		})

	mux := http.NewServeMux()
	api.HandlerWithOptions(strict, api.StdHTTPServerOptions{
		BaseURL:    apiPrefix,
		BaseRouter: mux,
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		},
	})

	return wrapValidatedMux(doc, mux), nil
}

// rejectUnknownQuery fails a request with a query parameter its operation does not declare. The validator
// ignores those, and a typo such as DELETE /reservation?user_id=alice would otherwise drop the filter and
// cancel whoever holds the reservation.
func rejectUnknownQuery(doc *openapi3.T) api.StrictMiddlewareFunc {
	declared := declaredQueryParams(doc)

	return func(f api.StrictHandlerFunc, operationID string) api.StrictHandlerFunc {
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
			if err := checkKnownQuery(declared, operationID, r); err != nil {
				return nil, err
			}

			return f(ctx, w, r, request)
		}
	}
}

// logAPIWrite logs every successful change made through the API, since the API has no login.
func (s *Server) logAPIWrite(f api.StrictHandlerFunc, operationID string) api.StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		resp, err := f(ctx, w, r, request)
		if err == nil && r.Method != http.MethodGet {
			req, _ := json.Marshal(request) //nolint:errchkjson // generated request types always marshal
			s.logger.Info("control API change",
				"operation", operationID,
				"request", string(req),
				"remote", r.RemoteAddr,
			)
		}

		return resp, err
	}
}

func (s *Server) writeAPIErrorFor(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apiError

	switch {
	case errors.As(err, &ae):
		writeAPIError(w, ae.status, ae.code, ae.msg)
	case errors.Is(err, policy.ErrGroupRequired):
		writeAPIError(w, http.StatusBadRequest, "group_required", err.Error())
	case errors.Is(err, policy.ErrInvalidDisplayName), errors.Is(err, policy.ErrInvalidCapacity):
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, policy.ErrUnknownUser),
		errors.Is(err, policy.ErrGroupNotFound),
		errors.Is(err, policy.ErrUnknownModel),
		errors.Is(err, policy.ErrUnknownAPIKey):
		writeAPIError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, policy.ErrNoReservation),
		errors.Is(err, policy.ErrIndefiniteReservation),
		errors.Is(err, policy.ErrStaleReservation),
		errors.Is(err, policy.ErrModelInUse),
		errors.Is(err, policy.ErrNoAutoReserveClient),
		errors.Is(err, policy.ErrStaticUser),
		errors.Is(err, policy.ErrDisplayNameTaken):
		writeAPIError(w, http.StatusConflict, "conflict", err.Error())
	default:
		s.logger.Error("control API request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal_error", err.Error())
	}
}

func codeForStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusConflict:
		return "conflict"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	default:
		return "internal_error"
	}
}

// writeAPIError writes the OpenAI-style error shape the proxy listener also uses.
func writeAPIError(w http.ResponseWriter, status int, code, msg string) {
	errType := "invalid_request_error"
	if status >= http.StatusInternalServerError {
		errType = "server_error"
	}

	var payload api.Error

	payload.Error.Code = code
	payload.Error.Message = msg
	payload.Error.Type = errType

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		return
	}
}

func isAPIPath(path string) bool {
	return path == apiPrefix || strings.HasPrefix(path, apiPrefix+"/")
}

// parseDuration parses an optional duration field. A missing field returns 0, which callers treat as
// indefinite. A present field must be greater than zero, because the engine reads zero as indefinite too.
func parseDuration(field string, raw *string) (time.Duration, error) {
	if raw == nil {
		return 0, nil
	}

	d, err := time.ParseDuration(*raw)
	if err != nil || d <= 0 {
		return 0, badRequest("%s must be a duration greater than zero, such as 30m or 2h", field)
	}

	return d, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}

	return *s
}

func optional[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}

	return &v
}

func formatRetention(d time.Duration) string {
	if d <= 0 {
		return "disabled"
	}

	const day = 24 * time.Hour
	if d%day == 0 {
		return fmt.Sprintf("%dd", d/day)
	}

	return d.String()
}

// controlAPI implements the generated api.StrictServerInterface on top of the policy engine.
type controlAPI struct {
	s *Server
}

var _ api.StrictServerInterface = controlAPI{}

func (c controlAPI) GetOpenAPISpec(
	context.Context, api.GetOpenAPISpecRequestObject,
) (api.GetOpenAPISpecResponseObject, error) {
	return api.GetOpenAPISpec200ApplicationyamlResponse{
		Body:          bytes.NewReader(api.Spec),
		ContentLength: int64(len(api.Spec)),
	}, nil
}

func (c controlAPI) GetStatus(ctx context.Context, _ api.GetStatusRequestObject) (api.GetStatusResponseObject, error) {
	c.s.maybeLazyRefresh(ctx)

	return api.GetStatus200JSONResponse(c.s.buildStatus()), nil
}

func (c controlAPI) ListActivity(
	_ context.Context, req api.ListActivityRequestObject,
) (api.ListActivityResponseObject, error) {
	q := activity.Query{}
	if req.Params.User != nil {
		q.User = *req.Params.User
	}

	if req.Params.Client != nil {
		q.Client = *req.Params.Client
	}

	if req.Params.Model != nil {
		q.Model = *req.Params.Model
	}

	if req.Params.Kind != nil {
		q.Kind = activity.Kind(*req.Params.Kind)
	}

	if req.Params.Endpoint != nil {
		q.Endpoint = *req.Params.Endpoint
	}

	if req.Params.Result != nil {
		q.Result = activity.ResultFilter(*req.Params.Result)
	}

	if req.Params.Reason != nil {
		q.Reason = *req.Params.Reason
	}

	if req.Params.Since != nil {
		q.Since = *req.Params.Since
	}

	if req.Params.Until != nil {
		q.Until = *req.Params.Until
	}

	if req.Params.Sort != nil {
		q.Sort = activity.SortOrder(*req.Params.Sort)
	}

	if req.Params.Before != nil {
		q.Before = uint64(*req.Params.Before) //nolint:gosec // schema requires >= 1
	}

	if req.Params.After != nil {
		q.After = uint64(*req.Params.After) //nolint:gosec // schema requires >= 1
	}

	if req.Params.Limit != nil {
		q.Limit = *req.Params.Limit
	}

	portalView := req.Params.PortalView != nil && *req.Params.PortalView
	if portalView && q.User != "" {
		q.ScopeSummaryToUser = true
	}

	var page activity.Page
	if c.s.activity != nil {
		page = c.s.activity.Query(q)
	} else {
		page.Events = []activity.Record{}
	}

	capacity := page.Capacity
	var admins map[string]bool
	if portalView {
		capacity = 0
		admins = c.s.adminUserSet()
	}

	out := api.ActivityPage{
		Total:    page.Total,
		Denied:   page.Denied,
		Matched:  page.Matched,
		Capacity: capacity,
		OldestAt: optional(page.OldestAt),
		Events:   make([]api.ActivityEvent, 0, len(page.Events)),
	}
	if page.NextBefore > 0 {
		nb := int64(page.NextBefore) //nolint:gosec // sequence counter never reaches 2^63
		out.NextBefore = &nb
	}

	for _, ev := range page.Events {
		e := apiActivityEvent(ev)
		if portalView {
			e.ReasonDetail = redactActivityReasonDetail(ev.Reason, ev.ReasonDetail, admins[ev.UserID])
		}
		out.Events = append(out.Events, e)
	}

	return api.ListActivity200JSONResponse(out), nil
}

func (c controlAPI) GetActivity(
	_ context.Context, req api.GetActivityRequestObject,
) (api.GetActivityResponseObject, error) {
	if c.s.activity == nil {
		return nil, &apiError{status: http.StatusNotFound, code: "not_found", msg: "activity event not found"}
	}

	rec, ok := c.s.activity.Get(uint64(req.Id)) //nolint:gosec // schema requires >= 1
	if !ok {
		return nil, &apiError{status: http.StatusNotFound, code: "not_found", msg: "activity event not found"}
	}

	ev := apiActivityEvent(rec)
	if req.Params.PortalView != nil && *req.Params.PortalView {
		ev.ReasonDetail = redactActivityReasonDetail(rec.Reason, rec.ReasonDetail, c.s.adminUserSet()[rec.UserID])
	}

	return api.GetActivity200JSONResponse(ev), nil
}

func (c controlAPI) GetConfig(
	context.Context, api.GetConfigRequestObject,
) (api.GetConfigResponseObject, error) {
	return api.GetConfig200JSONResponse(c.s.buildConfigSummary()), nil
}

func (c controlAPI) EnableMaintenance(
	_ context.Context, req api.EnableMaintenanceRequestObject,
) (api.EnableMaintenanceResponseObject, error) {
	var reason string
	if req.Body != nil {
		reason = deref(req.Body.Reason)
	}

	if err := c.s.engine.SetMaintenance(true, reason); err != nil {
		return nil, err
	}

	return api.EnableMaintenance204Response{}, nil
}

func (c controlAPI) DisableMaintenance(
	context.Context, api.DisableMaintenanceRequestObject,
) (api.DisableMaintenanceResponseObject, error) {
	if err := c.s.engine.SetMaintenance(false, ""); err != nil {
		return nil, err
	}

	return api.DisableMaintenance204Response{}, nil
}

func (c controlAPI) SetReservation(
	_ context.Context, req api.SetReservationRequestObject,
) (api.SetReservationResponseObject, error) {
	dur, err := parseDuration("duration", req.Body.Duration)
	if err != nil {
		return nil, err
	}

	if err = c.s.engine.SetReservationForGroup(
		deref(req.Body.Group),
		req.Body.User,
		dur,
		deref(req.Body.Reason),
	); err != nil {
		return nil, err
	}

	return api.SetReservation204Response{}, nil
}

func (c controlAPI) UpdateReservation(
	_ context.Context, req api.UpdateReservationRequestObject,
) (api.UpdateReservationResponseObject, error) {
	body := req.Body
	if (body.ExtendBy == nil) == (body.Reason == nil) {
		return nil, badRequest("exactly one of extend_by or reason must be set")
	}

	var start time.Time
	if body.StartAt != nil {
		start = *body.StartAt
	}

	groupID := deref(body.Group)
	if body.Reason != nil {
		if err := c.s.engine.SetReservationReasonForGroupAt(groupID, *body.Reason, start); err != nil {
			return nil, err
		}

		return api.UpdateReservation204Response{}, nil
	}

	delta, err := parseDuration("extend_by", body.ExtendBy)
	if err != nil {
		return nil, err
	}

	if delta > maxReservationExt {
		return nil, badRequest("extend_by must be at most 24h")
	}

	if err = c.s.engine.ExtendReservationForGroupAt(groupID, delta, start); err != nil {
		return nil, err
	}

	return api.UpdateReservation204Response{}, nil
}

func (c controlAPI) CancelReservation(
	_ context.Context, req api.CancelReservationRequestObject,
) (api.CancelReservationResponseObject, error) {
	groupID := deref(req.Params.Group)
	var err error
	if req.Params.User != nil {
		err = c.s.engine.CancelReservationForGroupUser(groupID, *req.Params.User)
	} else {
		err = c.s.engine.CancelReservationForGroup(groupID)
	}

	if err != nil {
		return nil, err
	}

	return api.CancelReservation204Response{}, nil
}

func (c controlAPI) PauseUser(_ context.Context, req api.PauseUserRequestObject) (api.PauseUserResponseObject, error) {
	var (
		dur    time.Duration
		reason string
	)

	if req.Body != nil {
		var err error
		if dur, err = parseDuration("duration", req.Body.Duration); err != nil {
			return nil, err
		}

		reason = deref(req.Body.Reason)
	}

	if err := c.s.engine.SetUserPauseWithReason(req.User, dur, "", reason); err != nil {
		return nil, err
	}

	return api.PauseUser204Response{}, nil
}

func (c controlAPI) ResumeUser(
	_ context.Context,
	req api.ResumeUserRequestObject,
) (api.ResumeUserResponseObject, error) {
	if err := c.s.engine.SetUserPauseWithReason(req.User, 0, "off", ""); err != nil {
		return nil, err
	}

	return api.ResumeUser204Response{}, nil
}

func (c controlAPI) SetUserAutoReserve(
	_ context.Context, req api.SetUserAutoReserveRequestObject,
) (api.SetUserAutoReserveResponseObject, error) {
	body := req.Body

	var err error

	switch {
	case !body.Enabled && body.Cooldown != nil:
		return nil, badRequest("cooldown can only be set when enabled is true")
	case !body.Enabled:
		err = c.s.engine.SetUserAutoReserve(req.User, false)
	case body.Cooldown == nil:
		err = c.s.engine.SetUserAutoReserve(req.User, true)
	default:
		var cooldown time.Duration
		if cooldown, err = parseDuration("cooldown", body.Cooldown); err != nil {
			return nil, err
		}

		err = c.s.engine.SetUserAutoReserveCooldown(req.User, cooldown)
	}

	if err != nil {
		return nil, err
	}

	return api.SetUserAutoReserve204Response{}, nil
}

func (c controlAPI) SetSelfReservationPolicy(
	_ context.Context, req api.SetSelfReservationPolicyRequestObject,
) (api.SetSelfReservationPolicyResponseObject, error) {
	if req.Body == nil {
		return nil, badRequest("request body is required")
	}

	raw := strings.TrimSpace(req.Body.MaxDuration)
	var dur time.Duration
	if !strings.EqualFold(raw, "off") && raw != "0" && raw != "0s" {
		var err error
		dur, err = time.ParseDuration(raw)
		if err != nil || dur < time.Second {
			return nil, badRequest("max_duration must be 0s (disabled) or at least 1s")
		}
	}

	if err := c.s.engine.SetMemberReservationMaxDuration(dur); err != nil {
		return nil, err
	}

	return api.SetSelfReservationPolicy204Response{}, nil
}

func (c controlAPI) ResetSelfReservationPolicy(
	_ context.Context, _ api.ResetSelfReservationPolicyRequestObject,
) (api.ResetSelfReservationPolicyResponseObject, error) {
	if err := c.s.engine.ResetMemberReservationMaxDuration(); err != nil {
		return nil, err
	}

	return api.ResetSelfReservationPolicy204Response{}, nil
}

func (c controlAPI) ResetUserBudgets(
	_ context.Context, req api.ResetUserBudgetsRequestObject,
) (api.ResetUserBudgetsResponseObject, error) {
	if err := c.s.engine.ResetUserBudgets(req.User); err != nil {
		return nil, err
	}

	return api.ResetUserBudgets204Response{}, nil
}

func (c controlAPI) RenameUser(
	_ context.Context, req api.RenameUserRequestObject,
) (api.RenameUserResponseObject, error) {
	if req.Body == nil {
		return nil, badRequest("request body is required")
	}

	name, err := c.s.engine.RenameProvisionedUser(req.User, req.Body.Name)
	if err != nil {
		return nil, err
	}

	return api.RenameUser200JSONResponse{Name: name}, nil
}

func (c controlAPI) DeleteUser(
	_ context.Context, req api.DeleteUserRequestObject,
) (api.DeleteUserResponseObject, error) {
	if err := c.s.engine.DeleteProvisionedUser(req.User); err != nil {
		return nil, err
	}

	return api.DeleteUser204Response{}, nil
}

func (c controlAPI) RevokeClientKey(
	_ context.Context, req api.RevokeClientKeyRequestObject,
) (api.RevokeClientKeyResponseObject, error) {
	if err := c.s.engine.RevokeAPIKey(req.Id, ""); err != nil {
		return nil, err
	}

	return api.RevokeClientKey204Response{}, nil
}

func (c controlAPI) SetUserSelfReserve(
	_ context.Context, req api.SetUserSelfReserveRequestObject,
) (api.SetUserSelfReserveResponseObject, error) {
	if req.Body == nil {
		return nil, badRequest("request body is required")
	}

	if err := c.s.engine.SetUserSelfReserve(req.User, req.Body.Enabled); err != nil {
		return nil, err
	}

	return api.SetUserSelfReserve204Response{}, nil
}

func (c controlAPI) ResetUserSelfReserve(
	_ context.Context, req api.ResetUserSelfReserveRequestObject,
) (api.ResetUserSelfReserveResponseObject, error) {
	if err := c.s.engine.ResetUserSelfReserve(req.User); err != nil {
		return nil, err
	}

	return api.ResetUserSelfReserve204Response{}, nil
}

func (c controlAPI) GetUserPortalPreview(
	_ context.Context, req api.GetUserPortalPreviewRequestObject,
) (api.GetUserPortalPreviewResponseObject, error) {
	snap := c.s.engine.Snapshot()
	var user *policy.UserSnapshot
	for i := range snap.Users {
		if snap.Users[i].ID == req.User {
			user = &snap.Users[i]
			break
		}
	}
	if user == nil {
		return nil, fmt.Errorf("%w %q", policy.ErrUnknownUser, req.User)
	}

	clientID := ""
	for _, cl := range user.Clients {
		if c.s.meta.Config != nil && c.s.meta.Config.Clients[cl.ID].Identity != "" {
			clientID = cl.ID
			break
		}
		if clientID == "" {
			clientID = cl.ID
		}
	}

	ms := c.s.buildMemberStatus(PortalCaller{
		UserID:   user.ID,
		UserName: user.Name,
		ClientID: clientID,
		Role:     user.Role,
	})
	var out api.GetUserPortalPreview200JSONResponse
	if err := remarshal(ms, &out); err != nil {
		return nil, err
	}

	return out, nil
}

func (c controlAPI) SetModelAccess(
	_ context.Context, req api.SetModelAccessRequestObject,
) (api.SetModelAccessResponseObject, error) {
	body := req.Body
	all := body.All != nil && *body.All
	clearOverrides := body.ClearOverrides != nil && *body.ClearOverrides

	if (body.Model != nil) == all {
		return nil, badRequest("exactly one of model or all: true must be set")
	}

	if all {
		if err := c.s.engine.SetAllModelsMemberEnabledWithOptions(body.MemberEnabled, clearOverrides); err != nil {
			return nil, err
		}

		return api.SetModelAccess204Response{}, nil
	}

	if err := c.s.engine.SetModelMemberEnabledWithOptions(*body.Model, body.MemberEnabled, clearOverrides); err != nil {
		return nil, err
	}

	return api.SetModelAccess204Response{}, nil
}

func (c controlAPI) SetUserModelAccess(
	_ context.Context, req api.SetUserModelAccessRequestObject,
) (api.SetUserModelAccessResponseObject, error) {
	rules := make([]policy.UserModelAccessRule, 0, len(req.Body.Rules))
	for _, r := range req.Body.Rules {
		rules = append(rules, policy.UserModelAccessRule{
			User:   r.User,
			Model:  r.Model,
			Access: policy.ModelAccess(r.Access),
		})
	}

	if err := c.s.engine.SetUserModelAccessBatch(rules); err != nil {
		return nil, err
	}

	return api.SetUserModelAccess204Response{}, nil
}

func (c controlAPI) PruneModel(
	_ context.Context,
	req api.PruneModelRequestObject,
) (api.PruneModelResponseObject, error) {
	if err := c.s.engine.PruneModel(req.Params.Model); err != nil {
		return nil, err
	}

	return api.PruneModel204Response{}, nil
}

func (c controlAPI) RefreshModels(
	ctx context.Context, _ api.RefreshModelsRequestObject,
) (api.RefreshModelsResponseObject, error) {
	if c.s.refresher == nil {
		return nil, &apiError{status: http.StatusBadGateway, code: "upstream_error", msg: "model refresh unavailable"}
	}

	ids, err := c.s.refresher.RefreshModels(ctx)
	if err != nil {
		return nil, &apiError{
			status: http.StatusBadGateway,
			code:   "upstream_error",
			msg:    "failed to refresh models: " + err.Error(),
		}
	}

	if ids == nil {
		ids = []string{}
	}

	return api.RefreshModels200JSONResponse{Models: ids}, nil
}

func (c controlAPI) SetGroupCapacity(
	_ context.Context, req api.SetGroupCapacityRequestObject,
) (api.SetGroupCapacityResponseObject, error) {
	var timeout time.Duration
	if req.Body.QueueTimeout != nil && strings.TrimSpace(*req.Body.QueueTimeout) != "" {
		d, err := time.ParseDuration(strings.TrimSpace(*req.Body.QueueTimeout))
		if err != nil || d <= 0 {
			return nil, &apiError{
				status: http.StatusBadRequest,
				code:   "invalid_request",
				msg:    "queue_timeout must be a positive Go duration",
			}
		}
		timeout = d
	}

	if err := c.s.engine.SetGroupCapacity(
		req.Group,
		req.Body.MaxConcurrentRequests,
		req.Body.MaxQueuedRequests,
		timeout,
	); err != nil {
		return nil, err
	}

	return api.SetGroupCapacity204Response{}, nil
}

func (c controlAPI) ResetGroupCapacity(
	_ context.Context, req api.ResetGroupCapacityRequestObject,
) (api.ResetGroupCapacityResponseObject, error) {
	if err := c.s.engine.ResetGroupCapacity(req.Group); err != nil {
		return nil, err
	}

	return api.ResetGroupCapacity204Response{}, nil
}

func (c controlAPI) AbortRequests(
	_ context.Context, req api.AbortRequestsRequestObject,
) (api.AbortRequestsResponseObject, error) {
	groupID := deref(req.Params.Group)
	if err := c.s.engine.ValidateGroup(groupID); err != nil {
		return nil, err
	}

	return api.AbortRequests200JSONResponse{Aborted: c.s.engine.AbortRequestsInGroup(groupID)}, nil
}

func (c controlAPI) CancelRequest(
	_ context.Context, req api.CancelRequestRequestObject,
) (api.CancelRequestResponseObject, error) {
	if !c.s.engine.CancelRequest(uint64(req.Id)) { //nolint:gosec // the schema requires id >= 1
		return nil, &apiError{status: http.StatusNotFound, code: "not_found", msg: "request already finished"}
	}

	return api.CancelRequest204Response{}, nil
}

func defaultUpstreamID(upstreamURL string, upstreams []policy.NamedUpstreamHealth) string {
	if upstreamURL != "" {
		return "default"
	}
	if len(upstreams) > 0 {
		return upstreams[0].ID
	}

	return ""
}

func (s *Server) buildStatus() api.Status {
	snap := s.engine.Snapshot()

	ver := s.meta.Version
	if ver == "" {
		ver = "dev"
	}

	selfResSecs := int(snap.MemberReservationMaxDuration / time.Second)
	var selfResDur *string
	if snap.MemberReservationMaxDuration > 0 {
		if selfResSecs == 0 {
			selfResSecs = 1
		}
		selfResDur = optional(formatDurationLabel(snap.MemberReservationMaxDuration))
	}

	topID := defaultUpstreamID(s.meta.UpstreamURL, snap.Upstreams)
	st := api.Status{
		Version:                             ver,
		Now:                                 snap.Now,
		AutoReserveCooldown:                 optional(formatCooldown(snap.AutoReserveCooldown)),
		MemberReservationMaxDuration:        selfResDur,
		MemberReservationMaxDurationSeconds: &selfResSecs,
		Maintenance: api.Maintenance{
			Enabled: snap.Maintenance,
			Reason:  optional(snap.MaintenanceReason),
		},
		Upstream: api.Upstream{
			Id:         optional(topID),
			Name:       optional(s.meta.UpstreamName),
			Type:       optional(s.meta.UpstreamType),
			Url:        optional(config.RedactURL(s.meta.UpstreamURL)),
			Healthy:    snap.Upstream.Healthy,
			CheckedAt:  optional(snap.Upstream.LastCheck),
			Error:      optional(snap.Upstream.LastError),
			ModelCount: modelCount(snap.Upstream),
			Runtime:    apiUpstreamRuntime(snap.UpstreamRuntime, topID),
		},
		Concurrency: api.Concurrency{
			InFlight: snap.TotalActiveInFlight,
			Counted:  snap.CountedActiveInFlight,
			Max:      snap.MaxConcurrentRequests,
		},
		Reservation:     apiReservation(snap),
		Users:           make([]api.User, 0, len(snap.Users)),
		Models:          make([]api.Model, 0, len(snap.DiscoveredModels)),
		UserModelAccess: make([]api.UserModelAccessRule, 0, len(snap.UserModelAccess)),
		StaleModels:     append([]string{}, snap.StaleModels...),
		Requests:        make([]api.ActiveRequest, 0, len(snap.ActiveRequestList)),
	}

	for _, r := range snap.UserModelAccess {
		st.UserModelAccess = append(st.UserModelAccess, api.UserModelAccessRule{
			User:   r.User,
			Model:  r.Model,
			Access: api.ModelAccess(r.Access),
		})
	}

	if s.meta.DashboardURL != "" || s.meta.ProxyURL != "" {
		st.Ui = &api.StatusUI{
			DashboardUrl: optional(config.RedactURLKeepQuery(s.meta.DashboardURL)),
			ProxyUrl:     optional(config.RedactURLKeepQuery(s.meta.ProxyURL)),
		}
	}

	for _, u := range snap.Users {
		st.Users = append(st.Users, apiUser(u))
	}

	upstreamGroupMap := make(map[string]string)
	if s.meta.Config != nil {
		for _, nu := range s.meta.Config.ResolvedUpstreams() {
			upstreamGroupMap[nu.ID] = nu.Config.Group
		}
	}

	if len(snap.Upstreams) > 0 {
		ups := make([]api.Upstream, 0, len(snap.Upstreams))
		for _, u := range snap.Upstreams {
			ups = append(ups, api.Upstream{
				Id:         optional(u.ID),
				Name:       optional(u.Name),
				Type:       optional(u.Type),
				Group:      optional(upstreamGroupMap[u.ID]),
				Url:        optional(config.RedactURL(u.URL)),
				Healthy:    u.Healthy,
				CheckedAt:  optional(u.LastCheck),
				Error:      optional(u.LastError),
				ModelCount: modelCount(u.UpstreamHealth),
				Runtime:    apiUpstreamRuntime(snap.UpstreamRuntime, u.ID),
			})
		}
		st.Upstreams = &ups
	}

	if len(snap.Groups) > 0 {
		groups := make([]api.GroupStatus, 0, len(snap.Groups))
		for _, g := range snap.Groups {
			groups = append(groups, apiGroupStatus(g, snap.AutoReserveCooldown))
		}
		st.Groups = &groups
	}

	ranks, scoredTotal := computeOverallRanks(snap.DiscoveredModels, s.meta.Models)
	for _, m := range snap.DiscoveredModels {
		st.Models = append(st.Models, s.buildAdminModel(snap, m, ranks, scoredTotal))
	}

	if snap.LiveStreamingRequests > 0 {
		v := snap.LiveStreamingRequests
		st.Concurrency.Streaming = &v
	}
	if snap.LiveStreamedTokens > 0 {
		v := snap.LiveStreamedTokens
		st.Concurrency.StreamedTokens = &v
	}

	st.Requests = buildAdminActiveRequests(snap.ActiveRequestList)
	if len(snap.QueuedRequests) > 0 {
		queue := buildAdminQueuedRequests(snap.QueuedRequests)
		st.Queue = &queue
	}

	return st
}

func (s *Server) buildAdminModel(snap policy.Snapshot, m string, ranks map[string]int, scoredTotal int) api.Model {
	mc := s.meta.Models[m]
	kind := api.Chat
	if mc.Kind != "" {
		kind = api.ModelKind(mc.Kind)
	} else if dk := snap.ModelKinds[m]; dk != "" {
		kind = api.ModelKind(dk)
	}
	var modelUpstreams *[]string
	if cands := snap.ModelUpstreamLists[m]; len(cands) > 1 {
		cp := slices.Clone(cands)
		modelUpstreams = &cp
	}
	am := api.Model{
		Id:                    m,
		Kind:                  &kind,
		Upstream:              optional(snap.ModelUpstreams[m]),
		Upstreams:             modelUpstreams,
		MemberEnabled:         snap.ModelMemberEnabled[m],
		MemberAccessChangedAt: optional(snap.ModelMemberChangedAt[m]),
		LastUsed:              optional(snap.ModelLastUsed[m]),
		Url:                   optional(resolveModelURL(m, mc.URL, s.meta.ModelURLTemplate)),
		Runtime:               apiModelRuntime(snap.ModelRuntime, m),
	}

	tags := make([]string, 0, len(mc.Tags))
	for _, raw := range mc.Tags {
		if t := strings.TrimSpace(raw); t != "" {
			tags = append(tags, t)
		}
	}
	if len(tags) > 0 {
		am.Tags = &tags
	}

	if mc.Scores.HasAny() {
		sc := &api.ModelScores{
			Overall: mc.Scores.Overall,
			Coding:  mc.Scores.Coding,
			General: mc.Scores.General,
			Source:  optional(strings.TrimSpace(mc.Scores.Source)),
			Url:     optional(strings.TrimSpace(mc.Scores.URL)),
		}
		if r := ranks[m]; r > 0 && scoredTotal >= 2 {
			sc.Rank = &r
			sc.ScoredTotal = &scoredTotal
		}

		am.Scores = sc
	}

	applyAdminModelMeta(&am, mc, snap.ModelContextWindows[m], snap.ModelCapabilities[m])

	return am
}

func buildAdminActiveRequests(list []policy.ActiveRequestSnapshot) []api.ActiveRequest {
	out := make([]api.ActiveRequest, 0, len(list))
	for _, r := range list {
		ar := api.ActiveRequest{
			Id:           int64(r.ID), //nolint:gosec // request IDs are a counter that never reaches 2^63
			User:         r.UserID,
			UserName:     r.UserName,
			Client:       r.ClientID,
			Model:        r.Model,
			Group:        optional(r.Group),
			Upstream:     optional(r.Upstream),
			StartedAt:    r.StartedAt,
			FirstTokenAt: optional(r.FirstTokenAt),
		}
		if r.StreamedTokens > 0 {
			toks := r.StreamedTokens
			ar.StreamedTokens = &toks
		}
		out = append(out, ar)
	}

	return out
}

func buildAdminQueuedRequests(list []policy.QueuedRequestSnapshot) []api.QueuedRequest {
	out := make([]api.QueuedRequest, 0, len(list))
	for _, q := range list {
		out = append(out, api.QueuedRequest{
			Id:        int64(q.ID), //nolint:gosec // request IDs are a counter that never reaches 2^63
			User:      q.UserID,
			UserName:  q.UserName,
			Client:    q.ClientID,
			Model:     q.Model,
			Group:     q.Group,
			Upstream:  optional(q.Upstream),
			QueuedAt:  q.QueuedAt,
			TimeoutAt: q.TimeoutAt,
		})
	}

	return out
}

func applyAdminModelMeta(
	am *api.Model,
	mc config.ModelConfig,
	discoveredCtx int,
	discoveredCaps config.ModelCapabilities,
) {
	if mc.ContextWindow != nil {
		am.ContextWindow = mc.ContextWindow
	} else if discoveredCtx > 0 {
		am.ContextWindow = &discoveredCtx
	}
	if mc.MaxOutputTokens != nil {
		am.MaxOutputTokens = mc.MaxOutputTokens
	}
	caps := mc.Capabilities.MergeDefaults(discoveredCaps)
	if caps.HasAny() {
		am.Capabilities = &api.ModelCapabilities{
			Tools:     caps.Tools,
			Reasoning: caps.Reasoning,
			Vision:    caps.Vision,
		}
	}
}

func apiReservation(snap policy.Snapshot) *api.Reservation {
	return apiGroupReservation(policy.GroupSnapshot{
		ReservationState:          snap.ReservationState,
		ReservationHolderID:       snap.ReservationHolderID,
		ReservationHolder:         snap.ReservationHolder,
		ReservationReason:         snap.ReservationReason,
		ReservationStartAt:        snap.ReservationStartAt,
		ReservationSelfReserved:   snap.ReservationSelfReserved,
		ReservationUntil:          snap.ReservationUntil,
		AutoReserveActive:         snap.AutoReserveActive,
		AutoReserveHolderCooldown: snap.AutoReserveHolderCooldown,
		AutoReserveMaxUntil:       snap.AutoReserveMaxUntil,
	}, snap.AutoReserveCooldown)
}

func apiUpstreamRuntime(m map[string]policy.UpstreamRuntime, upstreamID string) *api.UpstreamRuntime {
	rt, ok := m[upstreamID]
	if !ok {
		return nil
	}
	if rt.Error == "" && rt.MemoryUsedBytes == nil && rt.MemoryLimitBytes == nil {
		return nil
	}

	return &api.UpstreamRuntime{
		MemoryUsedBytes:  rt.MemoryUsedBytes,
		MemoryLimitBytes: rt.MemoryLimitBytes,
		Error:            optional(rt.Error),
	}
}

func apiGroupStatus(g policy.GroupSnapshot, defaultCooldown time.Duration) api.GroupStatus {
	maxQueued := g.MaxQueuedRequests
	gs := api.GroupStatus{
		Id:          g.ID,
		Name:        g.Name,
		AutoReserve: g.AutoReserve,
		Concurrency: api.Concurrency{
			InFlight: g.TotalActiveInFlight,
			Counted:  g.CountedActiveInFlight,
			Max:      g.MaxConcurrentRequests,
		},
		MaxQueuedRequests: &maxQueued,
	}
	if g.MaxQueuedRequests > 0 && g.QueueTimeout > 0 {
		gs.QueueTimeout = optional(formatCooldown(g.QueueTimeout))
	}
	if g.CapacityOverridden {
		v := true
		gs.CapacityOverridden = &v
	}
	if g.QueuedRequests > 0 {
		q := g.QueuedRequests
		gs.QueuedRequests = &q
	}

	gs.Reservation = apiGroupReservation(g, defaultCooldown)

	return gs
}

func apiGroupReservation(g policy.GroupSnapshot, defaultCooldown time.Duration) *api.Reservation {
	if g.ReservationState == policy.ReservationOpen {
		return nil
	}

	r := &api.Reservation{
		Kind:     api.Manual,
		User:     g.ReservationHolderID,
		UserName: g.ReservationHolder,
		Reason:   optional(g.ReservationReason),
		StartAt:  optional(g.ReservationStartAt),
	}
	if g.ReservationSelfReserved {
		v := true
		r.SelfReserved = &v
	}
	if g.ReservationState == policy.ReservationAutoReserve {
		r.Kind = api.Auto
		r.InUse = &g.AutoReserveActive
		cooldown := g.AutoReserveHolderCooldown
		if cooldown <= 0 {
			cooldown = defaultCooldown
		}
		if cooldown > 0 {
			r.Cooldown = optional(formatCooldown(cooldown))
		}
		if !g.AutoReserveActive && g.ReservationUntil > 0 {
			t := time.Unix(g.ReservationUntil, 0).UTC()
			r.Until = &t
		}
		r.MaxUntil = g.AutoReserveMaxUntil
	} else if g.ReservationUntil > 0 {
		t := time.Unix(g.ReservationUntil, 0).UTC()
		r.Until = &t
	}

	return r
}

func apiModelRuntime(m map[string]policy.ModelRuntime, modelID string) *api.ModelRuntime {
	mr, ok := m[modelID]
	if !ok || mr.State == "" {
		return nil
	}

	return &api.ModelRuntime{
		State:       api.ModelLoadState(mr.State),
		MemoryBytes: mr.MemoryBytes,
	}
}

// modelCount is absent until the first health check, so a checked upstream serving no models reports 0.
func modelCount(up policy.UpstreamHealth) *int {
	if up.LastCheck.IsZero() {
		return nil
	}

	return &up.ModelCount
}

func apiUser(u policy.UserSnapshot) api.User {
	out := api.User{
		Id:              u.ID,
		Name:            u.Name,
		Role:            api.UserRole(u.Role),
		Access:          apiAccess(u.AccessState),
		AutoReserve:     api.UserAutoReserve{Enabled: u.AutoReserveEnabled},
		SelfReserve:     u.SelfReserveEnabled,
		Clients:         make([]api.Client, 0, len(u.Clients)),
		LastActive:      optional(u.LastActive),
		SessionRequests: u.SessionRequests,
		SessionTokens:   u.SessionTokens,
	}

	if u.Provisioned {
		prov := true
		out.Provisioned = &prov
	}

	if u.AvailableAt < 0 {
		indef := true
		out.Indefinite = &indef
	} else if u.AvailableAt > 0 {
		at := time.Unix(u.AvailableAt, 0).UTC()
		out.AvailableAt = &at
	}

	if u.AutoReserveEnabled && u.AutoReserveCustomCooldown > 0 {
		out.AutoReserve.Cooldown = optional(formatCooldown(u.AutoReserveCustomCooldown))
	}

	if u.PausePreset != "" {
		out.Pause = &api.Pause{Until: u.PauseUntil, Reason: optional(u.PauseReason)}
	}

	if len(u.ActiveModels) > 0 {
		out.ActiveModels = &u.ActiveModels
	}

	for _, cl := range u.Clients {
		entry := api.Client{Id: cl.ID, AutoReserve: cl.AutoReserve}
		if cl.Key != nil {
			entry.Key = &api.APIKeyMetadata{
				Name:      cl.Key.Name,
				Prefix:    cl.Key.Prefix,
				CreatedAt: cl.Key.CreatedAt,
			}
		}
		out.Clients = append(out.Clients, entry)
	}

	out.Budgets = mapUserBudgets(
		u.Budgets,
		func(bs policy.BudgetStatus, availAt, oldestExp, estExhaust *time.Time) api.UserBudget {
			b := api.UserBudget{
				Id:                    bs.ID,
				Label:                 bs.Label,
				WindowSeconds:         bs.WindowSeconds,
				UsedSeconds:           bs.UsedSeconds,
				LimitSeconds:          bs.LimitSeconds,
				Utilization:           bs.Utilization,
				Exhausted:             bs.Exhausted,
				AvailableAt:           availAt,
				OldestExpires:         oldestExp,
				EstimatedExhaustionAt: estExhaust,
			}
			if len(bs.Releases) > 0 {
				rels := make([]api.BudgetRelease, 0, len(bs.Releases))
				for _, r := range bs.Releases {
					rels = append(rels, api.BudgetRelease{At: time.Unix(r.At, 0).UTC(), Seconds: r.Seconds})
				}
				b.Releases = &rels
			}

			return b
		},
	)

	return out
}

func mapUserBudgets[T any](
	in []policy.BudgetStatus,
	build func(bs policy.BudgetStatus, availAt, oldestExp, estExhaust *time.Time) T,
) *[]T {
	if len(in) == 0 {
		return nil
	}

	out := make([]T, 0, len(in))
	for _, bs := range in {
		var availAt, oldestExp, estExhaust *time.Time
		if bs.AvailableAt > 0 {
			t := time.Unix(bs.AvailableAt, 0).UTC()
			availAt = &t
		}
		if bs.OldestExpires > 0 {
			t := time.Unix(bs.OldestExpires, 0).UTC()
			oldestExp = &t
		}
		if bs.EstimatedExhaustionAt > 0 {
			t := time.Unix(bs.EstimatedExhaustionAt, 0).UTC()
			estExhaust = &t
		}
		out = append(out, build(bs, availAt, oldestExp, estExhaust))
	}

	return &out
}

func apiAccess(state policy.AccessState) api.UserAccess {
	switch state {
	case policy.AccessHoldingReservation:
		return api.UserAccessHoldingReservation
	case policy.AccessHoldingAutoReserve:
		return api.UserAccessHoldingAutoReserve
	case policy.AccessDeniedReservation, policy.AccessDeniedAutoReserve:
		return api.UserAccessWaiting
	case policy.AccessDeniedBlocked, policy.AccessDeniedBlockedIndef:
		return api.UserAccessPaused
	case policy.AccessAllowed:
	}

	return api.UserAccessAllowed
}

func apiActivityEvent(ev activity.Record) api.ActivityEvent {
	kind := api.ModelKind(ev.Kind)
	if kind == "" {
		kind = api.Chat
	}

	e := api.ActivityEvent{
		Id:           int64(ev.ID), //nolint:gosec // sequence counter never reaches 2^63
		At:           ev.At,
		Upstream:     ev.Upstream,
		User:         ev.UserID,
		UserName:     ev.UserName,
		Client:       ev.ClientID,
		Model:        ev.Model,
		Endpoint:     ev.Endpoint,
		Kind:         kind,
		Stream:       ev.Stream,
		Status:       ev.Status,
		Denied:       ev.Denied,
		Reason:       optional(ev.Reason),
		ReasonDetail: optional(ev.ReasonDetail),
	}
	if ev.RuntimeState != "" {
		rs := api.ModelLoadState(ev.RuntimeState)
		e.RuntimeState = &rs
	}
	if ev.Listener != "" {
		l := api.ActivityEventListener(ev.Listener)
		e.Listener = &l
	}

	if ev.Duration > 0 {
		ms := ev.Duration.Milliseconds()
		e.DurationMs = &ms
	}

	if ev.TTFT > 0 {
		ms := ev.TTFT.Milliseconds()
		e.TtftMs = &ms
	}

	if ev.DecodeSeconds > 0 {
		ds := ev.DecodeSeconds
		e.DecodeSeconds = &ds
	}

	if ev.HasUsage || ev.InputTokens > 0 || ev.CacheReadTokens > 0 || ev.OutputTokens > 0 {
		e.InputTokens = optional(ev.InputTokens)
		e.CacheReadTokens = optional(ev.CacheReadTokens)
		e.OutputTokens = optional(ev.OutputTokens)
	}

	return e
}

func (s *Server) buildConfigSummary() api.ConfigSummary {
	if s.meta.Config == nil {
		return api.ConfigSummary{
			Upstream: api.ConfigUpstream{
				Name: optional(s.meta.UpstreamName),
				Type: optional(s.meta.UpstreamType),
				Url:  config.RedactURL(s.meta.UpstreamURL),
			},
			Ui: api.ConfigUI{
				DashboardUrl:     optional(config.RedactURLKeepQuery(s.meta.DashboardURL)),
				ProxyUrl:         optional(config.RedactURLKeepQuery(s.meta.ProxyURL)),
				ModelUrlTemplate: optional(config.RedactURLKeepQuery(s.meta.ModelURLTemplate)),
			},
			Users:   []api.ConfigUser{},
			Clients: []api.ConfigClient{},
		}
	}

	return BuildConfigSummary(s.meta.Config)
}

func primaryGroup(raw string) string {
	g := strings.ToLower(strings.TrimSpace(raw))
	if g == "" {
		return "default"
	}

	return g
}

func primaryGroupCap(primaryID, rawGroup string, fallback int, groupCaps map[string]int) int {
	if primaryID == "" {
		return fallback
	}
	if capVal, ok := groupCaps[primaryGroup(rawGroup)]; ok {
		return capVal
	}

	return fallback
}

func toAPIModelKinds(raw []string) *[]api.ModelKind {
	if len(raw) == 0 {
		return nil
	}
	mk := make([]api.ModelKind, len(raw))
	for i, k := range raw {
		mk[i] = api.ModelKind(k)
	}
	return &mk
}

// BuildConfigSummary builds a redacted ConfigSummary from a loaded Config.
func BuildConfigSummary(cfg *config.Config) api.ConfigSummary {
	users := make([]api.ConfigUser, 0, len(cfg.Users))
	for id, u := range cfg.Users {
		users = append(users, api.ConfigUser{
			Id:          id,
			Name:        u.Name,
			Role:        api.ConfigUserRole(u.Role),
			SelfReserve: u.SelfReserve,
		})
	}
	slices.SortFunc(users, func(a, b api.ConfigUser) int {
		return strings.Compare(a.Id, b.Id)
	})

	clients := make([]api.ConfigClient, 0, len(cfg.Clients))
	for id, cl := range cfg.Clients {
		clients = append(clients, api.ConfigClient{
			Id:          id,
			User:        cl.User,
			HasKey:      strings.TrimSpace(cl.Key) != "",
			Identity:    optional(cl.Identity),
			AutoReserve: cl.AutoReserve,
			ModelKinds:  toAPIModelKinds(cl.ModelKinds),
		})
	}
	slices.SortFunc(clients, func(a, b api.ConfigClient) int {
		return strings.Compare(a.Id, b.Id)
	})

	var prefixes *[]string
	if len(cfg.Upstream.StripModelPrefixes) > 0 {
		p := slices.Clone(cfg.Upstream.StripModelPrefixes)
		prefixes = &p
	}

	var retryStatuses *[]int
	if len(cfg.Upstream.RetryOnStatus) > 0 {
		rs := slices.Clone(cfg.Upstream.RetryOnStatus)
		retryStatuses = &rs
	}

	resolvedGroups := cfg.ResolvedGroups()
	groupCaps := make(map[string]int, len(resolvedGroups))
	var apiGroups *[]api.ConfigGroup
	if len(resolvedGroups) > 0 {
		gs := make([]api.ConfigGroup, 0, len(resolvedGroups))
		for _, g := range resolvedGroups {
			groupCaps[g.ID] = g.MaxConcurrentRequests
			maxQueued := g.MaxQueuedRequests
			cg := api.ConfigGroup{
				Id:                    g.ID,
				Name:                  g.Name,
				AutoReserve:           g.AutoReserve,
				MaxConcurrentRequests: g.MaxConcurrentRequests,
				MaxQueuedRequests:     &maxQueued,
				Upstreams:             slices.Clone(g.Upstreams),
			}
			if g.MaxQueuedRequests > 0 && g.QueueTimeout > 0 {
				cg.QueueTimeout = optional(formatCooldown(g.QueueTimeout))
			}
			gs = append(gs, cg)
		}
		apiGroups = &gs
	}

	var apiUpstreams *[]api.ConfigUpstream
	if resolved := cfg.ResolvedUpstreams(); len(resolved) > 0 {
		ups := make([]api.ConfigUpstream, 0, len(resolved))
		for _, nu := range resolved {
			var nuPrefixes *[]string
			if len(nu.Config.StripModelPrefixes) > 0 {
				p := slices.Clone(nu.Config.StripModelPrefixes)
				nuPrefixes = &p
			}
			var nuRetry *[]int
			if len(nu.Config.RetryOnStatus) > 0 {
				rs := slices.Clone(nu.Config.RetryOnStatus)
				nuRetry = &rs
			}
			ups = append(ups, api.ConfigUpstream{
				Id:                    optional(nu.ID),
				Name:                  optional(nu.Config.Name),
				Type:                  optional(nu.Config.Type),
				Group:                 optional(nu.Config.Group),
				Url:                   config.RedactURL(nu.Config.URL),
				HasApiKey:             strings.TrimSpace(nu.Config.APIKey) != "",
				DefaultModelKind:      optional(nu.Config.DefaultModelKind),
				InjectStreamUsage:     nu.Config.InjectStreamUsage,
				StripModelPrefixes:    nuPrefixes,
				RetryOnStatus:         nuRetry,
				HeaderTimeout:         nu.Config.HeaderTimeout.String(),
				StreamWriteTimeout:    nu.Config.StreamWriteTimeout.String(),
				MaxBodyBytes:          nu.Config.MaxBodyBytes,
				MaxConcurrentRequests: groupCaps[nu.Config.Group],
			})
		}
		apiUpstreams = &ups
	}

	var autoProv *api.ConfigSummaryTrustedAutoProvision
	if cfg.TrustedAutoProvision != "" {
		v := api.ConfigSummaryTrustedAutoProvision(cfg.TrustedAutoProvision)
		autoProv = &v
	}

	var mcpCfg *api.ConfigMCP
	if cfg.MCP.Mode != "" {
		mcpCfg = &api.ConfigMCP{Mode: api.ConfigMCPMode(cfg.MCP.Mode)}
	}

	var budgets *map[string]api.ConfigBudget
	if len(cfg.Policy.Budgets) > 0 {
		bm := make(map[string]api.ConfigBudget, len(cfg.Policy.Budgets))
		for id, b := range cfg.Policy.Budgets {
			bm[id] = api.ConfigBudget{
				Window:        b.Window.String(),
				MaxActiveTime: b.MaxActiveTime.String(),
			}
		}
		budgets = &bm
	}

	primaryID := ""
	if strings.TrimSpace(cfg.Upstream.URL) != "" {
		primaryID = "default"
	}

	maxKeys := cfg.Policy.MaxUserAPIKeys

	return api.ConfigSummary{
		ProxyListen:          cfg.ProxyListen,
		TrustedProxyListen:   optional(cfg.TrustedProxyListen),
		TrustedHeader:        optional(cfg.TrustedHeader),
		TrustedNameHeader:    optional(cfg.TrustedNameHeader),
		TrustedAutoProvision: autoProv,
		AdminListen:          cfg.AdminListen,
		StateFile:            cfg.StateFile,
		Storage: &api.ConfigStorage{
			Path:      optional(cfg.Storage.Path),
			Retention: formatRetention(cfg.Storage.Retention),
		},
		Mcp:       mcpCfg,
		Upstreams: apiUpstreams,
		Groups:    apiGroups,
		Upstream: api.ConfigUpstream{
			Id:                 optional(primaryID),
			Name:               optional(cfg.Upstream.Name),
			Type:               optional(cfg.Upstream.Type),
			Group:              optional(primaryGroup(cfg.Upstream.Group)),
			Url:                config.RedactURL(cfg.Upstream.URL),
			HasApiKey:          strings.TrimSpace(cfg.Upstream.APIKey) != "",
			DefaultModelKind:   optional(cfg.Upstream.DefaultModelKind),
			InjectStreamUsage:  cfg.Upstream.InjectStreamUsage,
			StripModelPrefixes: prefixes,
			RetryOnStatus:      retryStatuses,
			HeaderTimeout:      cfg.Upstream.HeaderTimeout.String(),
			StreamWriteTimeout: cfg.Upstream.StreamWriteTimeout.String(),
			MaxBodyBytes:       cfg.Upstream.MaxBodyBytes,
			MaxConcurrentRequests: primaryGroupCap(
				primaryID,
				cfg.Upstream.Group,
				cfg.Upstream.MaxConcurrentRequests,
				groupCaps,
			),
		},
		Policy: api.ConfigPolicy{
			DefaultMemberAccess:                string(cfg.Policy.DefaultMemberAccess),
			AutoReserveCooldown:                cfg.Policy.AutoReserveCooldown.String(),
			DrainRetryTimeout:                  cfg.Policy.DrainRetryTimeout.String(),
			MemberAutoReserveMaxDuration:       cfg.Policy.MemberAutoReserveMaxDuration.String(),
			MemberAutoReserveReacquireCooldown: cfg.Policy.MemberAutoReserveReacquireCooldown.String(),
			MemberReservationMaxDuration:       cfg.Policy.MemberReservationMaxDuration.String(),
			MaxUserApiKeys:                     &maxKeys,
			ActivityBufferSize:                 cfg.Policy.ActivityBufferSize,
			Budgets:                            budgets,
		},
		Ui: api.ConfigUI{
			DashboardUrl:     optional(config.RedactURLKeepQuery(cfg.UI.DashboardURL)),
			ProxyUrl:         optional(config.RedactURLKeepQuery(cfg.UI.ProxyURL)),
			ModelUrlTemplate: optional(config.RedactURLKeepQuery(cfg.UI.ModelURLTemplate)),
		},
		Users:   users,
		Clients: clients,
	}
}
