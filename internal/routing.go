package menshen

import (
	"cmp"
	"fmt"
	mrand "math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

type ModelTarget struct {
	Provider string `toml:"provider"`
	Model    string `toml:"model"`
	Weight   *int   `toml:"weight"`
}

func Weight(v int) *int {
	return &v
}

func (t ModelTarget) EffectiveWeight() int {
	if t.Weight == nil {
		return 1
	}
	return *t.Weight
}

type templateSegment struct {
	literal      string
	captureIndex int // -1 = literal, 0 = full requested model ($0), >=1 = 1-based '*' capture ($1, $2, ...)
}

type compiledTarget struct {
	provider ProviderConfig
	model    string
	segments []templateSegment
	weight   int
}

type compiledRoute struct {
	pattern       string
	parts         []string // split by '*' when wildcardCount > 0
	literalLen    int
	wildcardCount int
	targets       []compiledTarget
}

type routeCandidate struct {
	provider      ProviderConfig
	modelOverride string
}

type weightedPool struct {
	targets     []compiledTarget
	totalWeight int
}

type modelRouter struct {
	exact     map[string]*compiledRoute
	wildcards []*compiledRoute
	// passthrough holds per-capability provider pools for non-audited paths
	// (e.g. /v1/models, /v1/messages/count_tokens). Key "" is the fallback
	// pool containing every referenced positive-weight provider.
	passthrough map[string]weightedPool
}

func compileModelRouter(
	providers map[string]ProviderConfig,
	models map[string][]ModelTarget,
) (map[string][]ModelTarget, *modelRouter, error) {
	if len(providers) == 0 {
		return nil, nil, fmt.Errorf("config.providers must contain at least one provider")
	}

	normProviders := make(map[string]ProviderConfig, len(providers))
	var singleProviderName string
	for name, p := range providers {
		if p.Name == "" {
			p.Name = name
		}
		normProviders[name] = p
		singleProviderName = name
	}

	if len(models) == 0 {
		if len(normProviders) > 1 {
			return nil, nil, fmt.Errorf("config.model_routes is required when multiple providers are configured")
		}
		models = map[string][]ModelTarget{
			"*": {{Provider: singleProviderName, Weight: Weight(1)}},
		}
	}

	normalizedModels := make(map[string][]ModelTarget, len(models))
	router := &modelRouter{
		exact: make(map[string]*compiledRoute),
	}

	for pattern, targets := range models {
		if strings.TrimSpace(pattern) == "" {
			return nil, nil, fmt.Errorf("config.model_routes: pattern must not be empty")
		}
		if strings.TrimSpace(pattern) != pattern {
			return nil, nil, fmt.Errorf("config.model_routes[%q]: pattern must not have leading or trailing whitespace", pattern)
		}
		if len(targets) == 0 {
			return nil, nil, fmt.Errorf("config.model_routes[%q] must contain at least one target", pattern)
		}

		wildcardCount := strings.Count(pattern, "*")
		route := &compiledRoute{
			pattern:       pattern,
			literalLen:    len(pattern) - wildcardCount,
			wildcardCount: wildcardCount,
			targets:       make([]compiledTarget, 0, len(targets)),
		}
		if wildcardCount > 0 {
			route.parts = strings.Split(pattern, "*")
		}

		hasPositiveWeight := false
		normTargets := make([]ModelTarget, 0, len(targets))
		for i, t := range targets {
			t.Provider = strings.TrimSpace(t.Provider)
			t.Model = strings.TrimSpace(t.Model)

			if t.Provider == "" {
				return nil, nil, fmt.Errorf("config.model_routes[%q][%d].provider is required", pattern, i)
			}
			prov, ok := normProviders[t.Provider]
			if !ok {
				return nil, nil, fmt.Errorf("config.model_routes[%q][%d]: unknown provider %q", pattern, i, t.Provider)
			}
			w := t.EffectiveWeight()
			if w < 0 {
				return nil, nil, fmt.Errorf("config.model_routes[%q][%d].weight must not be negative", pattern, i)
			}
			if w > 0 {
				hasPositiveWeight = true
			}
			t.Weight = Weight(w)

			segments, err := parseTargetTemplate(pattern, t.Model, wildcardCount)
			if err != nil {
				return nil, nil, fmt.Errorf("config.model_routes[%q][%d]: %w", pattern, i, err)
			}

			route.targets = append(route.targets, compiledTarget{
				provider: prov,
				model:    t.Model,
				segments: segments,
				weight:   w,
			})
			normTargets = append(normTargets, t)
		}

		if !hasPositiveWeight {
			return nil, nil, fmt.Errorf("config.model_routes[%q] must contain at least one target with positive weight", pattern)
		}

		sortCompiledTargets(route.targets)

		if wildcardCount == 0 {
			router.exact[pattern] = route
		} else {
			router.wildcards = append(router.wildcards, route)
		}
		normalizedModels[pattern] = normTargets
	}

	slices.SortFunc(router.wildcards, func(a, b *compiledRoute) int {
		return cmp.Or(
			cmp.Compare(b.literalLen, a.literalLen),
			cmp.Compare(a.wildcardCount, b.wildcardCount),
			cmp.Compare(a.pattern, b.pattern),
		)
	})

	router.initPassthroughPool()
	return normalizedModels, router, nil
}

func parseTargetTemplate(pattern, targetModel string, wildcardCount int) ([]templateSegment, error) {
	if targetModel == "" {
		return nil, nil
	}
	if strings.Contains(targetModel, "*") {
		return nil, fmt.Errorf("target model %q must not contain \"*\"; use $0, $1, ... placeholders instead", targetModel)
	}
	if !strings.Contains(targetModel, "$") {
		return []templateSegment{{literal: targetModel, captureIndex: -1}}, nil
	}

	var segments []templateSegment
	rest := targetModel
	for len(rest) > 0 {
		dollar := strings.IndexByte(rest, '$')
		if dollar < 0 {
			segments = append(segments, templateSegment{literal: rest, captureIndex: -1})
			break
		}
		if dollar > 0 {
			segments = append(segments, templateSegment{literal: rest[:dollar], captureIndex: -1})
		}
		rest = rest[dollar+1:]
		if len(rest) == 0 {
			return nil, fmt.Errorf("target model %q ends with trailing \"$\"; use $0, $1, ...", targetModel)
		}

		var digits string
		if rest[0] == '{' {
			end := strings.IndexByte(rest, '}')
			if end <= 1 {
				return nil, fmt.Errorf("target model %q contains invalid placeholder; use $0, $1, ...", targetModel)
			}
			digits = rest[1:end]
			for j := range len(digits) {
				if digits[j] < '0' || digits[j] > '9' {
					return nil, fmt.Errorf("target model %q contains invalid placeholder ${%s}; use $0, $1, ...", targetModel, digits)
				}
			}
			rest = rest[end+1:]
		} else {
			n := 0
			for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
				n++
			}
			if n == 0 {
				return nil, fmt.Errorf("target model %q contains invalid placeholder after \"$\"; use $0, $1, ...", targetModel)
			}
			digits = rest[:n]
			rest = rest[n:]
		}

		idx, err := strconv.Atoi(digits)
		if err != nil {
			return nil, fmt.Errorf("target model %q contains invalid capture index %q: %w", targetModel, digits, err)
		}
		if idx > wildcardCount {
			return nil, fmt.Errorf(
				"target model %q references $%d, but pattern %q only has %d \"*\" wildcard(s)",
				targetModel, idx, pattern, wildcardCount,
			)
		}
		segments = append(segments, templateSegment{captureIndex: idx})
	}

	return segments, nil
}

func sortCompiledTargets(targets []compiledTarget) {
	slices.SortFunc(targets, func(a, b compiledTarget) int {
		return cmp.Or(
			cmp.Compare(b.weight, a.weight),
			cmp.Compare(a.provider.Name, b.provider.Name),
			cmp.Compare(a.model, b.model),
		)
	})
}

// initPassthroughPool precomputes provider pools for passthrough requests.
// For each capability, the "*" catch-all rule's capability-compatible targets
// are preferred (keeping their weights); otherwise every positive-weight
// provider referenced by any rule that supports the capability is used with
// equal weight. The "" key holds all referenced providers as a last resort.
func (r *modelRouter) initPassthroughPool() {
	r.passthrough = make(map[string]weightedPool, 3)

	var catchAll *compiledRoute
	for _, route := range r.wildcards {
		if route.pattern == "*" {
			catchAll = route
			break
		}
	}

	referenced := make(map[string]ProviderConfig)
	collect := func(route *compiledRoute) {
		for _, t := range route.targets {
			if t.weight > 0 {
				referenced[t.provider.Name] = t.provider
			}
		}
	}
	for _, route := range r.exact {
		collect(route)
	}
	for _, route := range r.wildcards {
		collect(route)
	}

	equalPool := func(filter func(ProviderConfig) bool) weightedPool {
		var pool weightedPool
		for _, prov := range referenced {
			if filter(prov) {
				pool.targets = append(pool.targets, compiledTarget{provider: prov, weight: 1})
				pool.totalWeight++
			}
		}
		sortCompiledTargets(pool.targets)
		return pool
	}

	for _, capName := range []string{CapOpenAICompletions, CapAnthropicMessages} {
		var pool weightedPool
		if catchAll != nil {
			for _, t := range catchAll.targets {
				if t.weight > 0 && t.provider.HasCapability(capName) {
					pool.targets = append(pool.targets, t)
					pool.totalWeight += t.weight
				}
			}
		}
		if len(pool.targets) == 0 {
			pool = equalPool(func(p ProviderConfig) bool { return p.HasCapability(capName) })
		}
		if len(pool.targets) > 0 {
			r.passthrough[capName] = pool
		}
	}

	r.passthrough[""] = equalPool(func(ProviderConfig) bool { return true })
}

// pickPassthroughProvider selects a provider for a non-audited path, preferring
// providers whose capability matches the path's protocol family so that e.g.
// /v1/messages/count_tokens never lands on an OpenAI-only upstream.
func (r *modelRouter) pickPassthroughProvider(path string) ProviderConfig {
	capName := CapOpenAICompletions
	if isAnthropicPath(path) {
		capName = CapAnthropicMessages
	}
	pool, ok := r.passthrough[capName]
	if !ok {
		pool = r.passthrough[""]
	}
	idx := pickWeightedTargetIndex(pool.targets, pool.totalWeight)
	return pool.targets[idx].provider
}

func (r *modelRouter) match(requestedModel string) (*compiledRoute, []string, bool) {
	if route, ok := r.exact[requestedModel]; ok {
		return route, nil, true
	}
	for _, route := range r.wildcards {
		if ok, captures := matchWildcardParts(route.parts, requestedModel); ok {
			return route, captures, true
		}
	}
	return nil, nil, false
}

func matchWildcardParts(parts []string, input string) (bool, []string) {
	if len(parts) == 2 {
		prefix, suffix := parts[0], parts[1]
		if len(input) < len(prefix)+len(suffix) || !strings.HasPrefix(input, prefix) || !strings.HasSuffix(input, suffix) {
			return false, nil
		}
		return true, []string{input[len(prefix) : len(input)-len(suffix)]}
	}

	prefix, suffix := parts[0], parts[len(parts)-1]
	if len(input) < len(prefix)+len(suffix) || !strings.HasPrefix(input, prefix) || !strings.HasSuffix(input, suffix) {
		return false, nil
	}
	rest := input[len(prefix) : len(input)-len(suffix)]
	captures := make([]string, 0, len(parts)-1)
	for _, part := range parts[1 : len(parts)-1] {
		if part == "" {
			captures = append(captures, "")
			continue
		}
		idx := strings.Index(rest, part)
		if idx < 0 {
			return false, nil
		}
		captures = append(captures, rest[:idx])
		rest = rest[idx+len(part):]
	}
	captures = append(captures, rest)
	return true, captures
}

func resolveTargetModel(segments []templateSegment, requestedModel string, captures []string) string {
	if len(segments) == 0 {
		return ""
	}
	if len(segments) == 1 && segments[0].captureIndex == -1 {
		return segments[0].literal
	}

	var b strings.Builder
	for _, seg := range segments {
		switch {
		case seg.captureIndex == -1:
			b.WriteString(seg.literal)
		case seg.captureIndex == 0:
			b.WriteString(requestedModel)
		case seg.captureIndex-1 < len(captures):
			b.WriteString(captures[seg.captureIndex-1])
		}
	}
	return b.String()
}

func pickWeightedTargetIndex(pool []compiledTarget, totalWeight int) int {
	if len(pool) <= 1 || totalWeight <= 0 {
		return 0
	}
	pick := mrand.IntN(totalWeight)
	for i, target := range pool {
		if target.weight <= 0 {
			continue
		}
		pick -= target.weight
		if pick < 0 {
			return i
		}
	}
	return 0
}

// resolveCandidates matches requestedModel against the configured model routes,
// filters targets by protocol capability, picks the initial target by positive
// weight, and appends remaining targets (heaviest to lightest, ending with
// weight=0 standby targets) in deterministic failover order.
func (r *modelRouter) resolveCandidates(capName, requestedModel string) ([]routeCandidate, int, error) {
	route, captures, ok := r.match(requestedModel)
	if !ok {
		return nil, http.StatusBadRequest, fmt.Errorf("no route configured for model %q", requestedModel)
	}

	var matched []compiledTarget
	positiveWeight := 0
	for _, t := range route.targets {
		if t.provider.HasCapability(capName) {
			matched = append(matched, t)
			if t.weight > 0 {
				positiveWeight += t.weight
			}
		}
	}

	if len(matched) == 0 {
		return nil, http.StatusServiceUnavailable, fmt.Errorf("no provider configured for model %q with capability %q", requestedModel, capName)
	}

	pickedIdx := pickWeightedTargetIndex(matched, positiveWeight)
	candidates := make([]routeCandidate, 0, len(matched))

	type candidateKey struct {
		provider       string
		effectiveModel string
	}
	seen := make(map[candidateKey]struct{}, len(matched))
	appendUnique := func(t compiledTarget) {
		override := resolveTargetModel(t.segments, requestedModel, captures)
		effective := cmp.Or(override, requestedModel)
		key := candidateKey{provider: t.provider.Name, effectiveModel: effective}
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		candidates = append(candidates, routeCandidate{
			provider:      t.provider,
			modelOverride: override,
		})
	}

	appendUnique(matched[pickedIdx])
	for i, t := range matched {
		if i != pickedIdx {
			appendUnique(t)
		}
	}

	return candidates, http.StatusOK, nil
}

// resolveExplicitModelOverride checks whether the matched model route specifies
// a model rewrite for an explicitly pinned provider (/provider/<name>/...).
func (r *modelRouter) resolveExplicitModelOverride(providerName, requestedModel string) string {
	route, captures, ok := r.match(requestedModel)
	if !ok {
		return ""
	}
	for _, t := range route.targets {
		if t.provider.Name == providerName {
			return resolveTargetModel(t.segments, requestedModel, captures)
		}
	}
	return ""
}

// RouteSimulation describes how the gateway would route a request without
// sending any upstream traffic.
type RouteSimulation struct {
	RequestedModel  string                 `json:"requested_model"`
	Path            string                 `json:"path"`
	EffectivePath   string                 `json:"effective_path"`
	Capability      string                 `json:"capability"`
	Explicit        bool                   `json:"explicit"`
	PinnedProvider  string                 `json:"pinned_provider,omitempty"`
	Matched         bool                   `json:"matched"`
	MatchType       string                 `json:"match_type"` // "exact", "wildcard", "catch-all", "explicit", "none"
	MatchedPattern  string                 `json:"matched_pattern,omitempty"`
	Captures        map[string]string      `json:"captures,omitempty"`
	FailoverEnabled bool                   `json:"failover_enabled"`
	StatusCode      int                    `json:"status_code"`
	Error           string                 `json:"error,omitempty"`
	Targets         []RouteSimulatedTarget `json:"targets"`
}

type RouteSimulatedTarget struct {
	Provider       string  `json:"provider"`
	BaseURL        string  `json:"base_url"`
	Template       string  `json:"template,omitempty"`
	EffectiveModel string  `json:"effective_model"`
	Rewritten      bool    `json:"rewritten"`
	Weight         int     `json:"weight"`
	PrimaryChance  float64 `json:"primary_chance"` // 0..100 percentage among positive-weight eligible targets
	Role           string  `json:"role"`           // "primary", "standby", "skipped", "pinned"
	SkipReason     string  `json:"skip_reason,omitempty"`
}

func (g *Gateway) SimulateRoute(path, requestedModel string) RouteSimulation {
	path = strings.TrimSpace(path)
	if path == "" {
		path = "/v1/chat/completions"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	requestedModel = strings.TrimSpace(requestedModel)

	sim := RouteSimulation{
		RequestedModel: requestedModel,
		Path:           path,
		MatchType:      "none",
	}

	provider, effectivePath, explicit, err := g.resolveProvider(path)
	sim.EffectivePath = effectivePath
	sim.Explicit = explicit
	if err != nil {
		sim.StatusCode = http.StatusBadRequest
		sim.Error = err.Error()
		return sim
	}

	capName := CapOpenAICompletions
	if proto := findProtocol(effectivePath); proto != nil {
		capName = proto.Name()
	} else if isAnthropicPath(effectivePath) {
		capName = CapAnthropicMessages
	}
	sim.Capability = capName

	if explicit {
		sim.PinnedProvider = provider.Name
		sim.MatchType = "explicit"
		sim.FailoverEnabled = false

		var matchedPattern, template, override string
		var captures map[string]string
		if requestedModel != "" {
			if route, caps, ok := g.router.match(requestedModel); ok {
				matchedPattern = route.pattern
				if len(caps) > 0 {
					captures = buildCaptureMap(caps)
				}
				for _, t := range route.targets {
					if t.provider.Name == provider.Name {
						template = t.model
						override = resolveTargetModel(t.segments, requestedModel, caps)
						break
					}
				}
			}
		}

		sim.MatchedPattern = matchedPattern
		sim.Captures = captures
		sim.Matched = true
		sim.StatusCode = http.StatusOK
		effectiveModel := cmp.Or(override, requestedModel)
		sim.Targets = []RouteSimulatedTarget{{
			Provider:       provider.Name,
			BaseURL:        provider.BaseURL,
			Template:       template,
			EffectiveModel: effectiveModel,
			Rewritten:      override != "" && override != requestedModel,
			Weight:         1,
			PrimaryChance:  100,
			Role:           "pinned",
		}}
		return sim
	}

	if requestedModel == "" {
		sim.StatusCode = http.StatusBadRequest
		sim.Error = "model is required"
		return sim
	}

	route, caps, ok := g.router.match(requestedModel)
	if !ok {
		sim.StatusCode = http.StatusBadRequest
		sim.Error = fmt.Sprintf("no route configured for model %q", requestedModel)
		return sim
	}

	sim.MatchedPattern = route.pattern
	switch {
	case route.pattern == "*":
		sim.MatchType = "catch-all"
	case route.wildcardCount > 0:
		sim.MatchType = "wildcard"
	default:
		sim.MatchType = "exact"
	}
	if len(caps) > 0 {
		sim.Captures = buildCaptureMap(caps)
	}

	positiveWeight := 0
	eligibleCount := 0
	for _, t := range route.targets {
		if t.provider.HasCapability(capName) {
			eligibleCount++
			if t.weight > 0 {
				positiveWeight += t.weight
			}
		}
	}

	targets := make([]RouteSimulatedTarget, 0, len(route.targets))
	for _, t := range route.targets {
		override := resolveTargetModel(t.segments, requestedModel, caps)
		effectiveModel := cmp.Or(override, requestedModel)
		st := RouteSimulatedTarget{
			Provider:       t.provider.Name,
			BaseURL:        t.provider.BaseURL,
			Template:       t.model,
			EffectiveModel: effectiveModel,
			Rewritten:      override != "" && override != requestedModel,
			Weight:         t.weight,
		}
		if !t.provider.HasCapability(capName) {
			st.Role = "skipped"
			st.SkipReason = fmt.Sprintf("missing capability %q", capName)
		} else if t.weight > 0 {
			st.Role = "primary"
			if positiveWeight > 0 {
				st.PrimaryChance = float64(t.weight) * 100 / float64(positiveWeight)
			}
		} else {
			st.Role = "standby"
		}
		targets = append(targets, st)
	}

	sim.Targets = targets
	if eligibleCount == 0 {
		sim.Matched = false
		sim.StatusCode = http.StatusServiceUnavailable
		sim.Error = fmt.Sprintf("no provider configured for model %q with capability %q", requestedModel, capName)
		return sim
	}

	sim.Matched = true
	sim.StatusCode = http.StatusOK
	sim.FailoverEnabled = eligibleCount > 1
	return sim
}

func buildCaptureMap(captures []string) map[string]string {
	m := make(map[string]string, len(captures))
	for i, c := range captures {
		m["$"+strconv.Itoa(i+1)] = c
	}
	return m
}
