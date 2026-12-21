package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/utkuozdemir/kapi/api"
	"github.com/utkuozdemir/kapi/internal/config"
)

const (
	internalAPIBase = "http://kapi.internal/api/v1"
	maxMCPBodyBytes = 64 << 10 // 64 KiB
)

// NewHandler constructs a stateless Streamable HTTP MCP handler backed by apiHandler
// (the validated Control API mux). It returns (nil, nil) when mode is disabled.
func NewHandler(apiHandler http.Handler, version, mode string) (http.Handler, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" || mode == config.MCPModeDisabled {
		return nil, nil //nolint:nilnil // nil handler means MCP endpoint is disabled
	}
	if mode != config.MCPModeReadOnly && mode != config.MCPModeReadWrite {
		return nil, fmt.Errorf("invalid mcp mode %q", mode)
	}

	if version == "" {
		version = "dev"
	}

	client, err := api.NewClientWithResponses(
		internalAPIBase,
		api.WithHTTPClient(&http.Client{Transport: inProcessTransport{handler: apiHandler}}),
	)
	if err != nil {
		return nil, fmt.Errorf("create in-process API client: %w", err)
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "kapi", Version: version}, nil)
	registerReadTools(srv, client)
	if mode == config.MCPModeReadWrite {
		registerWriteTools(srv, client)
	}

	streamHandler := mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server {
		return srv
	}, &mcp.StreamableHTTPOptions{
		Stateless:           true,
		JSONResponse:        true,
		MaxRequestBodyBytes: maxMCPBodyBytes,
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("Origin")) > 0 {
			http.Error(w, "origin header rejected on /mcp", http.StatusForbidden)

			return
		}
		streamHandler.ServeHTTP(w, r.WithContext(withRemoteAddr(r.Context(), r.RemoteAddr)))
	}), nil
}

func jsonResult(status int, body []byte) (*mcp.CallToolResult, any, error) {
	text := strings.TrimSpace(string(body))
	if status < 200 || status >= 300 {
		if text == "" {
			text = fmt.Sprintf("HTTP %d", status)
		}

		return &mcp.CallToolResult{
			IsError: true,
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, nil, nil
	}
	if text == "" {
		text = "ok"
	}

	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}, nil, nil
}

type emptyInput struct{}

type listActivityInput struct {
	User     *string `json:"user,omitempty"     jsonschema:"Filter by user ID"`
	Client   *string `json:"client,omitempty"   jsonschema:"Filter by client ID"`
	Model    *string `json:"model,omitempty"    jsonschema:"Filter by model ID"`
	Kind     *string `json:"kind,omitempty"     jsonschema:"Filter by model kind"`
	Endpoint *string `json:"endpoint,omitempty" jsonschema:"Filter by endpoint"`
	Result   *string `json:"result,omitempty"   jsonschema:"Filter by result (ok, denied, error)"`
	Reason   *string `json:"reason,omitempty"   jsonschema:"Filter by denial or error reason"`
	Sort     *string `json:"sort,omitempty"     jsonschema:"Sort order: newest, oldest, or duration_desc"`
	Before   *int64  `json:"before,omitempty"   jsonschema:"Return events with ID less than this cursor"`
	After    *int64  `json:"after,omitempty"    jsonschema:"Return events with ID greater than this cursor"`
	Limit    *int    `json:"limit,omitempty"    jsonschema:"Maximum events to return (1-500)"`
}

type idInput struct {
	ID int64 `json:"id" jsonschema:"Numeric identifier"`
}

type usageInput struct {
	Range   *string `json:"range,omitempty"    jsonschema:"Time range: 6h, 24h, 7d, or 30d"`
	GroupBy *string `json:"group_by,omitempty" jsonschema:"Group by: user, model, client, kind, or endpoint"`
	User    *string `json:"user,omitempty"     jsonschema:"Filter by user ID"`
	Client  *string `json:"client,omitempty"   jsonschema:"Filter by client ID"`
	Model   *string `json:"model,omitempty"    jsonschema:"Filter by model ID"`
	Kind    *string `json:"kind,omitempty"     jsonschema:"Filter by model kind"`
}

type sharedUsageInput struct {
	Range *string `json:"range,omitempty" jsonschema:"Time range: 6h, 24h, 7d, or 30d"`
	User  *string `json:"user,omitempty"  jsonschema:"Optional user ID to scope model totals and self breakdown"`
}

func registerReadTools(srv *mcp.Server, client *api.ClientWithResponses) {
	readAnn := &mcp.ToolAnnotations{ReadOnlyHint: true}

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_status",
		Description: "Get current kapi status including maintenance, reservation, groups, capacity, upstreams, users, models, active requests, and queued requests.",
		Annotations: readAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.GetStatusWithResponse(ctx)
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_activity",
		Description: "List recent proxy request activity events with optional filters.",
		Annotations: readAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listActivityInput) (*mcp.CallToolResult, any, error) {
		params := &api.ListActivityParams{
			User:     in.User,
			Client:   in.Client,
			Model:    in.Model,
			Endpoint: in.Endpoint,
			Reason:   in.Reason,
			Before:   in.Before,
			After:    in.After,
			Limit:    in.Limit,
		}
		if in.Sort != nil {
			s := api.ListActivityParamsSort(*in.Sort)
			params.Sort = &s
		}
		if in.Kind != nil {
			k := api.ModelKind(*in.Kind)
			params.Kind = &k
		}
		if in.Result != nil {
			r := api.ListActivityParamsResult(*in.Result)
			params.Result = &r
		}
		resp, err := client.ListActivityWithResponse(ctx, params)
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_activity",
		Description: "Get full details for a single activity event by ID.",
		Annotations: readAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.GetActivityWithResponse(ctx, in.ID, nil)
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_usage",
		Description: "Get aggregated usage report by time range and grouping.",
		Annotations: readAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in usageInput) (*mcp.CallToolResult, any, error) {
		params := &api.GetUsageParams{User: in.User, Client: in.Client, Model: in.Model}
		if in.Kind != nil {
			k := api.ModelKind(*in.Kind)
			params.Kind = &k
		}
		if in.Range != nil {
			r := api.UsageRange(*in.Range)
			params.Range = &r
		}
		if in.GroupBy != nil {
			g := api.UsageGroupBy(*in.GroupBy)
			params.GroupBy = &g
		}
		resp, err := client.GetUsageWithResponse(ctx, params)
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_shared_usage",
		Description: "Get redacted shared usage summary across users.",
		Annotations: readAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sharedUsageInput) (*mcp.CallToolResult, any, error) {
		params := &api.GetSharedUsageParams{User: in.User}
		if in.Range != nil {
			r := api.UsageRange(*in.Range)
			params.Range = &r
		}
		resp, err := client.GetSharedUsageWithResponse(ctx, params)
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_config",
		Description: "Get the active non-secret kapi configuration summary.",
		Annotations: readAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.GetConfigWithResponse(ctx)
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})
}

func normalizeOptionalString(in *string) *string {
	if in == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*in)
	if trimmed == "" {
		return nil
	}

	return &trimmed
}

type setReservationInput struct {
	Group    *string `json:"group,omitempty"  jsonschema:"Optional contention group ID (required when multiple groups exist)"`
	User     string  `json:"user"             jsonschema:"User ID to reserve for"`
	Duration string  `json:"duration"         jsonschema:"Positive Go duration (e.g. 30m, 2h) or 'indefinite'"`
	Reason   *string `json:"reason,omitempty" jsonschema:"Optional reservation reason"`
}

type updateReservationInput struct {
	Group    *string `json:"group,omitempty"     jsonschema:"Optional contention group ID (required when multiple groups exist)"`
	ExtendBy *string `json:"extend_by,omitempty" jsonschema:"Positive Go duration to extend (e.g. 30m, 1h)"`
	Reason   *string `json:"reason,omitempty"    jsonschema:"New reservation note (empty string clears)"`
	StartAt  *string `json:"start_at,omitempty"  jsonschema:"Optional RFC3339 start_at precondition"`
}

type cancelReservationInput struct {
	Group *string `json:"group,omitempty" jsonschema:"Optional contention group ID (required when multiple groups exist)"`
	User  *string `json:"user,omitempty"  jsonschema:"Only cancel if held by this user ID"`
}

type setGroupCapacityInput struct {
	Group                 string  `json:"group"                   jsonschema:"Contention group ID"`
	MaxConcurrentRequests int     `json:"max_concurrent_requests" jsonschema:"Max parallel counted inference requests (0 for unlimited)"`
	MaxQueuedRequests     int     `json:"max_queued_requests"     jsonschema:"Max requests waiting in fair queue (0 to disable queueing)"`
	QueueTimeout          *string `json:"queue_timeout,omitempty" jsonschema:"Optional positive Go duration (defaults to 30s when queueing is enabled)"`
}

type groupIDInput struct {
	Group string `json:"group" jsonschema:"Contention group ID"`
}

type abortRequestsInput struct {
	Group *string `json:"group,omitempty" jsonschema:"Optional contention group ID"`
}

type maintenanceInput struct {
	Reason *string `json:"reason,omitempty" jsonschema:"Optional maintenance reason"`
}

type selfReservationPolicyInput struct {
	MaxDuration string `json:"max_duration" jsonschema:"Go duration >= 1s, or 0s/off to disable"`
}

type pauseUserInput struct {
	User     string  `json:"user"             jsonschema:"User ID"`
	Duration string  `json:"duration"         jsonschema:"Positive Go duration (e.g. 30m, 2h) or 'indefinite'"`
	Reason   *string `json:"reason,omitempty" jsonschema:"Optional pause reason"`
}

type userIDInput struct {
	User string `json:"user" jsonschema:"User ID"`
}

type userAutoReserveInput struct {
	User     string  `json:"user"               jsonschema:"User ID"`
	Enabled  bool    `json:"enabled"            jsonschema:"Whether Auto-Reserve is enabled for this user"`
	Cooldown *string `json:"cooldown,omitempty" jsonschema:"Optional positive Go duration cooldown override"`
}

type userSelfReserveInput struct {
	User    string `json:"user"    jsonschema:"User ID"`
	Enabled bool   `json:"enabled" jsonschema:"Whether portal self-reservation is allowed"`
}

type clientIDInput struct {
	ID string `json:"id" jsonschema:"Runtime client ID to revoke"`
}

type modelAccessInput struct {
	Model          *string `json:"model,omitempty"           jsonschema:"Model ID (mutually exclusive with all)"`
	All            *bool   `json:"all,omitempty"             jsonschema:"Apply to all discovered models"`
	MemberEnabled  bool    `json:"member_enabled"            jsonschema:"Whether members can use the model"`
	ClearOverrides *bool   `json:"clear_overrides,omitempty" jsonschema:"Clear per-user overrides"`
}

type userModelAccessInput struct {
	User   string `json:"user"   jsonschema:"User ID"`
	Model  string `json:"model"  jsonschema:"Model ID"`
	Access string `json:"access" jsonschema:"allow, deny, or inherit"`
}

type modelIDInput struct {
	Model string `json:"model" jsonschema:"Model ID to prune"`
}

func parseOptionalTime(raw *string) (*time.Time, error) {
	if raw == nil {
		return nil, nil //nolint:nilnil // optional parameter omitted
	}
	trimmed := strings.TrimSpace(*raw)
	if trimmed == "" {
		return nil, errors.New("start_at must not be empty")
	}
	t, err := time.Parse(time.RFC3339, trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid start_at RFC3339 timestamp: %w", err)
	}

	return &t, nil
}

func resolveExplicitDuration(raw string) (*string, error) {
	trimmed := strings.TrimSpace(raw)
	if strings.EqualFold(trimmed, "indefinite") {
		return nil, nil //nolint:nilnil // explicit indefinite omits duration
	}
	if trimmed == "" {
		return nil, errors.New("duration must be a positive Go duration or 'indefinite'")
	}

	return &trimmed, nil
}

func registerWriteTools(srv *mcp.Server, client *api.ClientWithResponses) {
	// Omit explicit DestructiveHint: false so MCP clients treat writes conservatively (SDK default true).
	writeAnn := &mcp.ToolAnnotations{ReadOnlyHint: false}
	destructiveAnn := &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(true)}

	registerReservationAndMaintTools(srv, client, writeAnn, destructiveAnn)
	registerGroupCapacityTools(srv, client, writeAnn)
	registerUserAndModelTools(srv, client, writeAnn, destructiveAnn)
}

func registerReservationAndMaintTools(
	srv *mcp.Server,
	client *api.ClientWithResponses,
	writeAnn, destructiveAnn *mcp.ToolAnnotations,
) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "set_reservation",
		Description: "Set an exclusive manual reservation for a user.",
		Annotations: destructiveAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in setReservationInput) (*mcp.CallToolResult, any, error) {
		dur, err := resolveExplicitDuration(in.Duration)
		if err != nil {
			return &mcp.CallToolResult{ //nolint:nilerr // MCP reports validation errors as tool error results
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
			}, nil, nil
		}
		resp, err := client.SetReservationWithResponse(ctx, api.SetReservationJSONRequestBody{
			Group:    normalizeOptionalString(in.Group),
			User:     in.User,
			Duration: dur,
			Reason:   in.Reason,
		})
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "update_reservation",
		Description: "Extend the active reservation or update its reason note.",
		Annotations: writeAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in updateReservationInput) (*mcp.CallToolResult, any, error) {
		ts, err := parseOptionalTime(in.StartAt)
		if err != nil {
			return &mcp.CallToolResult{ //nolint:nilerr // MCP reports validation errors as tool error results
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
			}, nil, nil
		}
		resp, err := client.UpdateReservationWithResponse(ctx, api.UpdateReservationJSONRequestBody{
			Group:    normalizeOptionalString(in.Group),
			ExtendBy: in.ExtendBy,
			Reason:   in.Reason,
			StartAt:  ts,
		})
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "cancel_reservation",
		Description: "Cancel the active reservation, optionally guarded by holder user ID.",
		Annotations: destructiveAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in cancelReservationInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.CancelReservationWithResponse(ctx, &api.CancelReservationParams{
			Group: normalizeOptionalString(in.Group),
			User:  in.User,
		})
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "enable_maintenance",
		Description: "Enable maintenance drain mode, stopping new admissions while letting in-flight requests finish.",
		Annotations: writeAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in maintenanceInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.EnableMaintenanceWithResponse(ctx, api.EnableMaintenanceJSONRequestBody{
			Reason: in.Reason,
		})
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "disable_maintenance",
		Description: "Disable maintenance drain mode and resume normal admissions.",
		Annotations: writeAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.DisableMaintenanceWithResponse(ctx)
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "set_self_reservation_policy",
		Description: "Set the global maximum duration for portal self-reservations (0s or off disables).",
		Annotations: writeAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in selfReservationPolicyInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.SetSelfReservationPolicyWithResponse(
			ctx,
			api.SetSelfReservationPolicyJSONRequestBody{MaxDuration: in.MaxDuration},
		)
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})
}

func registerProvisionedUserTools(
	srv *mcp.Server,
	client *api.ClientWithResponses,
	writeAnn *mcp.ToolAnnotations,
	destructiveAnn *mcp.ToolAnnotations,
) {
	type userIDInput struct {
		User string `json:"user" jsonschema:"auto-provisioned user ID"`
	}
	type renameUserInput struct {
		User string `json:"user" jsonschema:"auto-provisioned user ID"`
		Name string `json:"name" jsonschema:"new display name"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "rename_user",
		Description: "Rename an auto-provisioned user's display name.",
		Annotations: writeAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in renameUserInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.RenameUserWithResponse(ctx, in.User, api.RenameUserJSONRequestBody{Name: in.Name})
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "delete_user",
		Description: "Remove an auto-provisioned user and its owned runtime state.",
		Annotations: destructiveAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in userIDInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.DeleteUserWithResponse(ctx, in.User)
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})
}

func registerUserAndModelTools(
	srv *mcp.Server,
	client *api.ClientWithResponses,
	writeAnn, destructiveAnn *mcp.ToolAnnotations,
) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "pause_user",
		Description: "Pause a user's access for a duration or indefinitely.",
		Annotations: writeAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in pauseUserInput) (*mcp.CallToolResult, any, error) {
		dur, err := resolveExplicitDuration(in.Duration)
		if err != nil {
			return &mcp.CallToolResult{ //nolint:nilerr // MCP reports validation errors as tool error results
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
			}, nil, nil
		}
		resp, err := client.PauseUserWithResponse(ctx, in.User, api.PauseUserJSONRequestBody{
			Duration: dur,
			Reason:   in.Reason,
		})
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "resume_user",
		Description: "Clear any active pause on a user.",
		Annotations: writeAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in userIDInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.ResumeUserWithResponse(ctx, in.User)
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "set_user_auto_reserve",
		Description: "Enable or disable Auto-Reserve for a user, with an optional cooldown override.",
		Annotations: writeAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in userAutoReserveInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.SetUserAutoReserveWithResponse(ctx, in.User, api.SetUserAutoReserveJSONRequestBody{
			Enabled:  in.Enabled,
			Cooldown: in.Cooldown,
		})
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "set_user_self_reserve",
		Description: "Allow or disallow portal self-reservations for one user.",
		Annotations: writeAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in userSelfReserveInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.SetUserSelfReserveWithResponse(ctx, in.User, api.SetUserSelfReserveJSONRequestBody{
			Enabled: in.Enabled,
		})
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "reset_user_budgets",
		Description: "Reset all rolling active-time budgets for a user.",
		Annotations: destructiveAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in userIDInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.ResetUserBudgetsWithResponse(ctx, in.User)
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	registerProvisionedUserTools(srv, client, writeAnn, destructiveAnn)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "revoke_client_key",
		Description: "Revoke a runtime-created portal API key client.",
		Annotations: destructiveAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in clientIDInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.RevokeClientKeyWithResponse(ctx, in.ID)
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "set_model_access",
		Description: "Enable or disable member access for one model or all discovered models.",
		Annotations: writeAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in modelAccessInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.SetModelAccessWithResponse(ctx, api.SetModelAccessJSONRequestBody{
			Model:          in.Model,
			All:            in.All,
			MemberEnabled:  in.MemberEnabled,
			ClearOverrides: in.ClearOverrides,
		})
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "set_user_model_access",
		Description: "Set a per-user override (allow, deny, or inherit) for one model.",
		Annotations: writeAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in userModelAccessInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.SetUserModelAccessWithResponse(ctx, api.SetUserModelAccessJSONRequestBody{
			Rules: []api.UserModelAccessRule{{
				User:   in.User,
				Model:  in.Model,
				Access: api.ModelAccess(strings.ToLower(strings.TrimSpace(in.Access))),
			}},
		})
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "prune_model",
		Description: "Remove a stale model entry from state.",
		Annotations: destructiveAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in modelIDInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.PruneModelWithResponse(ctx, &api.PruneModelParams{Model: in.Model})
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "refresh_models",
		Description: "Re-query configured upstreams for their current model catalogs.",
		Annotations: writeAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.RefreshModelsWithResponse(ctx)
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "cancel_request",
		Description: "Cancel one in-flight or queued inference request by ID.",
		Annotations: destructiveAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.CancelRequestWithResponse(ctx, in.ID)
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "abort_requests",
		Description: "Abort in-flight and queued requests (all during maintenance, or non-holder requests otherwise).",
		Annotations: destructiveAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in abortRequestsInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.AbortRequestsWithResponse(ctx, &api.AbortRequestsParams{
			Group: normalizeOptionalString(in.Group),
		})
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})
}

func registerGroupCapacityTools(
	srv *mcp.Server,
	client *api.ClientWithResponses,
	writeAnn *mcp.ToolAnnotations,
) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "set_group_capacity",
		Description: "Set runtime concurrency and fair-queue limits for a contention group.",
		Annotations: writeAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in setGroupCapacityInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.SetGroupCapacityWithResponse(ctx, in.Group, api.SetGroupCapacityJSONRequestBody{
			MaxConcurrentRequests: in.MaxConcurrentRequests,
			MaxQueuedRequests:     in.MaxQueuedRequests,
			QueueTimeout:          normalizeOptionalString(in.QueueTimeout),
		})
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "reset_group_capacity",
		Description: "Reset a contention group back to its configured capacity and fair-queue limits.",
		Annotations: writeAnn,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in groupIDInput) (*mcp.CallToolResult, any, error) {
		resp, err := client.ResetGroupCapacityWithResponse(ctx, in.Group)
		if err != nil {
			return nil, nil, err
		}

		return jsonResult(resp.StatusCode(), resp.Body)
	})
}
