package ctl

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/utkuozdemir/kapi/api"
)

func writeJSON(w io.Writer, body []byte) error {
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, bytes.TrimSpace(body), "", "  "); err != nil {
		_, writeErr := fmt.Fprintf(w, "%s\n", strings.TrimSpace(string(body)))

		return writeErr
	}
	pretty.WriteByte('\n')
	_, err := w.Write(pretty.Bytes())

	return err
}

func formatAPIError(status int, body []byte, asJSON bool) string {
	trimmed := strings.TrimSpace(string(body))
	if asJSON && len(trimmed) > 0 {
		return trimmed
	}

	var payload api.Error
	if err := json.Unmarshal(body, &payload); err == nil && payload.Error.Message != "" {
		return fmt.Sprintf("HTTP %d: %s", status, payload.Error.Message)
	}
	if trimmed != "" {
		return fmt.Sprintf("HTTP %d: %s", status, trimmed)
	}

	return fmt.Sprintf("HTTP %d", status)
}

func formatAccessLevels(levels *[]api.UserAccessLevel) string {
	if levels == nil {
		return "normal for everyone"
	}

	parts := make([]string, 0, len(*levels))
	for _, al := range *levels {
		part := fmt.Sprintf("%s for %s", al.Level, al.UserName)
		if al.Until != nil {
			part += fmt.Sprintf(" (until %s)", al.Until.Local().Format("2006-01-02 15:04"))
		}
		parts = append(parts, part)
	}

	return strings.Join(parts, ", ")
}

func writeStatusGroups(w io.Writer, st *api.Status) {
	if st.Groups != nil && len(*st.Groups) > 1 {
		_, _ = fmt.Fprintln(w, "Groups:")
		for _, g := range *st.Groups {
			slots := fmt.Sprintf("%d active", g.Concurrency.InFlight)
			if g.Concurrency.Max > 0 {
				slots = fmt.Sprintf(
					"%d active (counted %d / %d)",
					g.Concurrency.InFlight,
					g.Concurrency.Counted,
					g.Concurrency.Max,
				)
			}
			if g.QueuedRequests != nil && *g.QueuedRequests > 0 {
				slots = fmt.Sprintf("%s, %d queued", slots, *g.QueuedRequests)
			}
			_, _ = fmt.Fprintf(w, "  - %s (%s): %s, %s\n", g.Name, g.Id, formatAccessLevels(g.AccessLevels), slots)
		}

		return
	}

	var accessLevels *[]api.UserAccessLevel
	if st.Groups != nil && len(*st.Groups) == 1 {
		accessLevels = (*st.Groups)[0].AccessLevels
	}
	_, _ = fmt.Fprintf(w, "Access:      %s\n", formatAccessLevels(accessLevels))
	_, _ = fmt.Fprintf(w, "In-flight:   %d", st.Concurrency.InFlight)
	if st.Concurrency.Max > 0 {
		_, _ = fmt.Fprintf(w, " (counted %d / %d)", st.Concurrency.Counted, st.Concurrency.Max)
	}
	if st.Queue != nil && len(*st.Queue) > 0 {
		_, _ = fmt.Fprintf(w, ", %d queued", len(*st.Queue))
	}
	_, _ = fmt.Fprintln(w)
}

func writeStatusTable(w io.Writer, st *api.Status) error {
	_, _ = fmt.Fprintf(w, "kapi %s\n", st.Version)
	if st.Maintenance.Enabled {
		reason := ""
		if st.Maintenance.Reason != nil && *st.Maintenance.Reason != "" {
			reason = " (" + *st.Maintenance.Reason + ")"
		}
		_, _ = fmt.Fprintf(w, "Maintenance: ON%s\n", reason)
	} else {
		_, _ = fmt.Fprintln(w, "Maintenance: off")
	}

	writeStatusGroups(w, st)

	upstreams := []api.Upstream{st.Upstream}
	if st.Upstreams != nil && len(*st.Upstreams) > 0 {
		upstreams = *st.Upstreams
	}
	_, _ = fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "UPSTREAM\tTYPE\tHEALTH\tMODELS\tMEMORY")
	if err := writeUpstreamsRows(tw, upstreams); err != nil {
		return err
	}

	_, _ = fmt.Fprintln(w)
	tw = tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "USER\tROLE\tACCESS\tCLIENTS\tREQUESTS")
	for _, u := range st.Users {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\n", u.Id, u.Role, u.Access, len(u.Clients), u.SessionRequests)
	}
	if err := tw.Flush(); err != nil {
		return err
	}

	_, _ = fmt.Fprintln(w)
	tw = tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "MODEL\tKIND\tMEMBERS\tRUNTIME")
	for _, m := range st.Models {
		kind := "-"
		if m.Kind != nil {
			kind = string(*m.Kind)
		}
		access := "admin-only"
		if m.MemberEnabled {
			access = "enabled"
		}
		rt := "-"
		if m.Runtime != nil {
			rt = string(m.Runtime.State)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", m.Id, kind, access, rt)
	}

	return tw.Flush()
}

func writeUpstreamsRows(tw *tabwriter.Writer, upstreams []api.Upstream) error {
	for _, u := range upstreams {
		name := ""
		if u.Name != nil {
			name = *u.Name
		}
		if name == "" && u.Id != nil {
			name = *u.Id
		}
		uType := ""
		if u.Type != nil {
			uType = *u.Type
		}
		health := "offline"
		if u.Healthy {
			health = "healthy"
		}
		models := "-"
		if u.ModelCount != nil {
			models = strconv.Itoa(*u.ModelCount)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", name, uType, health, models, formatUpstreamMem(u.Runtime))
	}

	return tw.Flush()
}

func formatUpstreamMem(rt *api.UpstreamRuntime) string {
	if rt == nil {
		return "-"
	}
	switch {
	case rt.Error != nil && *rt.Error != "":
		return "error"
	case rt.MemoryUsedBytes != nil && rt.MemoryLimitBytes != nil:
		return fmt.Sprintf(
			"%.1f / %.1f GiB",
			float64(*rt.MemoryUsedBytes)/(1<<30),
			float64(*rt.MemoryLimitBytes)/(1<<30),
		)
	case rt.MemoryUsedBytes != nil:
		return fmt.Sprintf("%.1f GiB", float64(*rt.MemoryUsedBytes)/(1<<30))
	default:
		return "-"
	}
}
