package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Upstream serves the episode directory from two live routes. Both answer
// with an HTTP 200 empty body under the V5 playback profile, so they are
// signed with the ordinary Passport envelope; the scene-tagged preload route
// is dead upstream and is never requested.
//
// The two live routes differ in both their request body and their response
// envelope:
//
//   - app (multi_video_detail/v1/) nests the rows under data[seriesID].video_data
//     and answers with the complete directory for any body shape.
//   - single (video_detail/v1/) answers with a flat data.video_data envelope and
//     only serves its own request profile.
type seriesDirectoryRoute struct {
	name    string
	path    string
	body    map[string]any
	timeout time.Duration
	// flat marks a route whose envelope carries the episode rows directly under
	// data.video_data instead of data[seriesID].video_data.
	flat bool
	// single marks a route that serves one series at a time.
	single bool
}

// seriesDirectoryRoutes lists the episode-directory routes in the order they
// are attempted. The first route that yields a usable answer wins. The
// per-route budgets add up to less than the directory deadline, so a stalled
// route can never starve the last one.
func seriesDirectoryRoutes() []seriesDirectoryRoute {
	return []seriesDirectoryRoute{
		{
			name: "app", path: seriesDetailAppPath, timeout: 8 * time.Second,
			body: map[string]any{
				"series_id": "",
				"biz_param": map[string]any{"detail_page_version": 0, "disable_digg_stat": false, "disable_video_relate_book": false, "need_all_video_definition": false, "need_mp4_align": false, "source": 7, "use_os_player": false, "use_server_dns": false},
			},
		},
		{
			name: "single", path: seriesDetailSinglePath, timeout: 6 * time.Second, flat: true, single: true,
			body: map[string]any{
				"series_id": "",
				"biz_param": map[string]any{"caller_scene": "single_col", "detail_page_version": 0, "from_video_id": "", "need_all_video_definition": false, "need_mp4_align": false, "source": 4, "video_id_type": 1},
			},
		},
	}
}

// seriesDirectoryPayload requests the episode directory for one series with the
// given identity and returns the first route that produced a complete
// directory. A route that answers with an empty body, a business error or a
// partial directory never becomes the result.
func (c *hongguoClient) seriesDirectoryPayload(ctx context.Context, session accountSession, seriesID string) (map[string]any, error) {
	client := newPassportClient(session)
	client.base = c.apiBase
	client.http.Transport = c.httpClient.Transport
	return client.seriesDirectoryCompletePayload(ctx, []string{seriesID})
}

// seriesDirectoryPayloadMulti requests the episode directory for several
// series with one identity. One comma-separated request is preferred. The
// result is tolerant: a series that upstream did not describe is simply
// absent, so one unusable card never discards the others.
func (c *hongguoClient) seriesDirectoryPayloadMulti(ctx context.Context, session accountSession, seriesIDs []string) (map[string]any, error) {
	client := newPassportClient(session)
	client.base = c.apiBase
	client.http.Transport = c.httpClient.Transport
	return client.seriesDirectoryPayloadMulti(ctx, seriesIDs)
}

// seriesDirectoryPayloadMulti requests the episode directory for several
// series with one identity. One comma-separated request is preferred. The
// result is tolerant: a series that upstream did not describe is simply
// absent, so one unusable card never discards the others.
func (c *passportClient) seriesDirectoryPayloadMulti(ctx context.Context, seriesIDs []string) (map[string]any, error) {
	ids := make([]string, 0, len(seriesIDs))
	for _, id := range seriesIDs {
		if id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, errors.New("剧集身份无效")
	}
	return c.seriesDirectoryRoutePayload(ctx, ids, false)
}

// seriesDirectoryCompletePayload tries every directory route in order and
// returns the first payload that forms a complete episode directory for every
// requested series. A preview or a mismatched identity never becomes the
// result, and the chain continues with the next route.
func (c *passportClient) seriesDirectoryCompletePayload(ctx context.Context, seriesIDs []string) (map[string]any, error) {
	return c.seriesDirectoryRoutePayload(ctx, seriesIDs, true)
}

// seriesDirectoryRoutePayload tries every directory route in order and returns
// the first payload that carries the requested series.
//
// A complete directory is required by the playback path: the payload must
// parse into the full episode list of every requested series. The metadata
// path is tolerant instead: upstream may describe only part of a batch, and
// the consumer skips whatever is missing.
func (c *passportClient) seriesDirectoryRoutePayload(ctx context.Context, seriesIDs []string, complete bool) (map[string]any, error) {
	var lastErr error
	for _, route := range seriesDirectoryRoutes() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if route.single && len(seriesIDs) > 1 {
			// The single-detail route serves one series per request.
			continue
		}
		body := make(map[string]any, len(route.body))
		for key, value := range route.body {
			body[key] = value
		}
		body["series_id"] = strings.Join(seriesIDs, ",")
		routeCtx, stop := context.WithTimeout(ctx, route.timeout)
		payload, err := c.cloudJSON(routeCtx, route.path, http.MethodPost, nil, body)
		stop()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			// A business error means upstream understood the request but
			// declined it. The next route is a different endpoint with a
			// different request profile, so it may still answer.
			lastErr = fmt.Errorf("%s: %w", route.name, err)
			continue
		}
		if route.flat {
			payload = seriesDirectoryNestPayload(payload, seriesIDs[0])
		}
		if !seriesDirectoryPayloadAccepts(payload, seriesIDs, complete) {
			lastErr = fmt.Errorf("%s: %w", route.name, errors.New("分集目录不完整或身份不一致，请重试"))
			continue
		}
		return payload, nil
	}
	if lastErr == nil {
		lastErr = errors.New("分集目录不完整或身份不一致，请重试")
	}
	return nil, lastErr
}

// seriesDirectoryNestPayload rewrites a flat directory envelope into the
// nested data[seriesID] shape, so every consumer reads one structure.
func seriesDirectoryNestPayload(payload map[string]any, seriesID string) map[string]any {
	data, ok := asMap(payload["data"])
	if !ok {
		return payload
	}
	return map[string]any{"code": payload["code"], "data": map[string]any{seriesID: data}}
}

// seriesDirectoryPayloadAccepts reports whether the payload may become the
// result of a directory request.
//
// A complete directory is not enough on its own: the presence of a video_data
// block alone must never become a preview, so every requested series has to
// parse into its full episode list. The tolerant mode only requires that
// upstream described at least one of the requested series, because a batch may
// legitimately cover just part of the list.
func seriesDirectoryPayloadAccepts(payload map[string]any, seriesIDs []string, complete bool) bool {
	if complete {
		for _, id := range seriesIDs {
			if _, err := parseSeriesDirectoryEntry(payload["code"], seriesDirectoryEntry(payload, id), id); err != nil {
				return false
			}
		}
		return true
	}
	for _, id := range seriesIDs {
		if _, ok := seriesDirectoryVideoData(payload, id); ok {
			return true
		}
	}
	return false
}

// seriesDirectoryVideoData extracts the video_data object that owns the
// episode rows for the requested series.
func seriesDirectoryVideoData(payload map[string]any, seriesID string) (map[string]any, bool) {
	data, ok := asMap(payload["data"])
	if !ok {
		return nil, false
	}
	entry, ok := asMap(data[seriesID])
	if !ok {
		return nil, false
	}
	video, ok := asMap(entry["video_data"])
	if !ok || len(video) == 0 {
		return nil, false
	}
	return video, true
}
