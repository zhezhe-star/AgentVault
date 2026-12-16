package auto

import "testing"

// TestEntrypointRecognition covers the three tier entrypoint aliases: they
// must be recognized (and no ordinary alias mistaken for one).
func TestEntrypointRecognition(t *testing.T) {
	for _, name := range []string{"auto", "auto-deep", "auto-bg"} {
		if !IsEntrypoint(name) {
			t.Fatalf("%s should be an entrypoint", name)
		}
	}
	for _, name := range []string{"glm-5.4", "auto-deep-pro", "Auto", "", "autobg", "haiku"} {
		if IsEntrypoint(name) {
			t.Fatalf("%s must not be an entrypoint", name)
		}
	}
}

// TestClassifySignalPriority walks the v1 signal priority: thinking >
// alias semantics > tools structure > size > fail-safe routine.
func TestClassifySignalPriority(t *testing.T) {
	cases := []struct {
		name     string
		req      Request
		wantTier Tier
		wantRule string
	}{
		{"thinking wins over everything", Request{Thinking: true, AliasHint: "haiku", MaxTokens: 16}, TierDeep, "thinking-on"},
		{"haiku alias", Request{AliasHint: "claude-3-5-haiku"}, TierBackground, "alias-haiku"},
		{"no tools -> routine fail-safe", Request{}, TierRoutine, "no-tools"},
		{"small max_tokens alone stays routine", Request{MaxTokens: 512}, TierRoutine, "small-max-tokens"},
		{"tools present -> tools-present routine", Request{Tools: 3}, TierRoutine, "tools-present"},
		{"utterly empty", Request{}, TierRoutine, "no-tools"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tier, rule := Classify(tc.req, DefaultRules)
			if tier != tc.wantTier || rule != tc.wantRule {
				t.Fatalf("got (%s,%s), want (%s,%s)", tier, rule, tc.wantTier, tc.wantRule)
			}
		})
	}
}

// TestDeepNeverDowngrades pins the blacklist by construction: with
// thinking on, no other signal can pull the tier below deep.
func TestDeepNeverDowngrades(t *testing.T) {
	req := Request{Thinking: true, AliasHint: "haiku", Tools: 0, MaxTokens: 100}
	tier, _ := Classify(req, DefaultRules)
	if tier != TierDeep {
		t.Fatalf("deep downgraded to %s", tier)
	}
}

// TestDecideTargets checks the initial in-plan target table: deep ->
// glm-5.4, routine/background -> glm-5.3-flash, and the long-context deep
// override.
func TestDecideTargets(t *testing.T) {
	targets := DefaultTargets()
	long := Request{ContextChars: LongContextTokens * 4 * 2} // far over threshold

	d := Decide(EntrypointAuto, Request{Thinking: true}, nil, targets)
	if d.Tier != TierDeep || d.TargetModel != "glm-5.4" {
		t.Fatalf("auto+thinking: %+v", d)
	}
	d = Decide(EntrypointAuto, Request{}, nil, targets)
	if d.Tier != TierRoutine || d.TargetModel != "glm-5.3-flash" {
		t.Fatalf("auto fallback: %+v", d)
	}
	d = Decide(EntrypointDeep, Request{}, nil, targets)
	if !d.PinnedTier || d.Tier != TierDeep || d.TargetModel != "glm-5.4" || d.MatchedRule != "pinned-deep" {
		t.Fatalf("pinned deep: %+v", d)
	}
	d = Decide(EntrypointBG, Request{Thinking: true}, nil, targets)
	if !d.PinnedTier || d.Tier != TierBackground || d.TargetModel != "glm-5.3-flash" {
		t.Fatalf("pinned bg ignores thinking: %+v", d)
	}
	d = Decide(EntrypointDeep, long, nil, targets)
	if d.MatchedRule != "pinned-deep/long-context" || d.TargetModel != targets.LongContextTarget {
		t.Fatalf("deep long-context: %+v", d)
	}
}

// TestDecideOverflowNeverInM6A: the decision layer must not propose
// overflow in M6-A (owner-gated path arrives with M6-6).
func TestDecideOverflowNeverInM6A(t *testing.T) {
	for _, ep := range EntryPoints {
		if d := Decide(ep, Request{Thinking: true}, nil, DefaultTargets()); d.NeedsOverflow {
			t.Fatalf("%s proposed overflow: %+v", ep, d)
		}
	}
}

// TestExtractFeatures reads the wire signals out of raw bodies: Anthropic
// thinking, OpenAI reasoning_effort / reasoning object, tools count,
// max_tokens and rough context size.
func TestExtractFeatures(t *testing.T) {
	anthropic := []byte(`{"model":"auto","thinking":{"type":"enabled"},"max_tokens":4096,
		"tools":[{"name":"bash"}],"system":"ignore me","messages":[{"role":"user","content":"hi"}]}`)
	r := ExtractFeatures(anthropic, "auto")
	if !r.Thinking || r.Tools != 1 || r.MaxTokens != 4096 || r.ContextChars == 0 {
		t.Fatalf("anthropic features: %+v", r)
	}

	openaiThinking := []byte(`{"model":"auto","reasoning_effort":"high","messages":[]}`)
	if !ExtractFeatures(openaiThinking, "auto").Thinking {
		t.Fatal("reasoning_effort=high must signal deep")
	}
	openaiNone := []byte(`{"model":"auto","reasoning_effort":"none","messages":[]}`)
	if ExtractFeatures(openaiNone, "auto").Thinking {
		t.Fatal("reasoning_effort=none must not signal deep")
	}
	reasoningObj := []byte(`{"model":"auto","reasoning":{"effort":"medium"},"messages":[]}`)
	if !ExtractFeatures(reasoningObj, "auto").Thinking {
		t.Fatal("reasoning.effort must signal deep")
	}
	plain := []byte(`{"model":"auto","messages":[{"role":"user","content":"x"}]}`)
	if ExtractFeatures(plain, "auto").Thinking {
		t.Fatal("plain body must not signal deep")
	}
}

// TestDecideSticky pins the cache-affinity principle (design §8): a
// healthy session binding keeps the request on its model. Staying put is a
// sticky decision with no cost — the prefix cache is preserved — even when
// the table's fresh pick differs; only a real move is priced (see
// TestDecideLongContextOutranksAffinity).
func TestDecideSticky(t *testing.T) {
	targets := DefaultTargets()

	// Bound model == fresh pick: pure sticky note, no rebind cost.
	d := Decide(EntrypointAuto, Request{BoundModel: "glm-5.3-flash"}, nil, targets)
	if d.TargetModel != "glm-5.3-flash" || d.CacheRebind != 0 {
		t.Fatalf("sticky same-model: %+v", d)
	}
	if !contains(d.Reason, "sticky session kept") {
		t.Fatalf("reason: %q", d.Reason)
	}

	// Bound model differs from the fresh pick (deep upgrade): the bound
	// model wins (跳过重选). Nothing moves, so nothing is lost: no
	// "/rebind" marker, no cost, and the skipped pick is named for audit.
	req := Request{Thinking: true, BoundModel: "glm-5.3-flash", ContextChars: 4000}
	d = Decide(EntrypointDeep, req, nil, targets)
	if d.TargetModel != "glm-5.3-flash" {
		t.Fatalf("bound model must win over fresh pick: %+v", d)
	}
	if d.CacheRebind != 0 {
		t.Fatalf("staying put must not be priced as a rebind: %+v", d)
	}
	if contains(d.MatchedRule, "/rebind") || contains(d.Reason, "cache rebind") {
		t.Fatalf("staying put must not be annotated as a rebind: %+v", d)
	}
	if !contains(d.Reason, "sticky session kept glm-5.3-flash") || !contains(d.Reason, "fresh pick glm-5.4 skipped") {
		t.Fatalf("skipped fresh pick not audited: %+v", d)
	}

	// No binding: untouched behavior.
	d = Decide(EntrypointDeep, Request{Thinking: true}, nil, targets)
	if d.TargetModel != "glm-5.4" || d.CacheRebind != 0 {
		t.Fatalf("no binding: %+v", d)
	}
}

// TestDecideLongContextOutranksAffinity reproduces the 12-07 ping-pong: a
// deep session bound to glm-5.4 grows past the long-context threshold. The
// override must win over the binding (the base alias rejects oversize
// contexts), be priced as the one real rebind, and — because the proxy
// writes TargetModel back into the binding — every later request of the
// session must be sticky on glm-5.4[1m] with no further rebind.
func TestDecideLongContextOutranksAffinity(t *testing.T) {
	targets := DefaultTargets()
	oversized := Request{ContextChars: LongContextTokens*4 + 4000}

	// Request 1: bound to glm-5.4, context just went oversize -> move.
	d := Decide(EntrypointDeep, Request{BoundModel: "glm-5.4", ContextChars: oversized.ContextChars}, nil, targets)
	if d.TargetModel != targets.LongContextTarget {
		t.Fatalf("long-context override must outrank the binding: %+v", d)
	}
	if d.CacheRebind != int64(oversized.ContextChars/4) {
		t.Fatalf("the one real rebind must be priced: %+v", d)
	}
	if !contains(d.MatchedRule, "/long-context") || !contains(d.MatchedRule, "/rebind") {
		t.Fatalf("rebind not annotated: %+v", d)
	}

	// Request 2+: binding now holds the [1m] variant -> sticky, no cost.
	for i := 0; i < 3; i++ {
		d = Decide(EntrypointDeep, Request{BoundModel: targets.LongContextTarget, ContextChars: oversized.ContextChars}, nil, targets)
		if d.TargetModel != targets.LongContextTarget || d.CacheRebind != 0 {
			t.Fatalf("request %d must stay on %s without cost: %+v", i+2, targets.LongContextTarget, d)
		}
		if contains(d.MatchedRule, "/rebind") || !contains(d.Reason, "sticky session kept "+targets.LongContextTarget) {
			t.Fatalf("request %d must be sticky, not a rebind: %+v", i+2, d)
		}
	}

	// Context later shrinks below the threshold: the session keeps the [1m]
	// binding (safe default — switching back would drop the cache for
	// nothing) and is sticky, not a rebind.
	d = Decide(EntrypointDeep, Request{BoundModel: targets.LongContextTarget, ContextChars: 4000}, nil, targets)
	if d.TargetModel != targets.LongContextTarget || d.CacheRebind != 0 || contains(d.MatchedRule, "/rebind") {
		t.Fatalf("shrunk context must keep the [1m] binding stickily: %+v", d)
	}
	if !contains(d.Reason, "fresh pick glm-5.4 skipped") {
		t.Fatalf("declined downgrade not audited: %+v", d)
	}

	// A routine session bound to glm-5.3-flash that goes oversize moves to
	// the long-context target too (flash rejects >200k contexts).
	d = Decide(EntrypointAuto, Request{BoundModel: "glm-5.3-flash", ContextChars: oversized.ContextChars}, nil, targets)
	if d.TargetModel != targets.LongContextTarget || d.CacheRebind == 0 || !contains(d.MatchedRule, "/rebind") {
		t.Fatalf("routine oversize must move off flash: %+v", d)
	}

	// Background never takes the long-context override: its binding wins.
	d = Decide(EntrypointBG, Request{BoundModel: "glm-5.3-flash", ContextChars: oversized.ContextChars}, nil, targets)
	if d.TargetModel != "glm-5.3-flash" || d.CacheRebind != 0 || contains(d.MatchedRule, "/long-context") {
		t.Fatalf("background must not take the long-context override: %+v", d)
	}

	// Unbound oversize request: routed to the long-context target, no cost.
	d = Decide(EntrypointDeep, oversized, nil, targets)
	if d.TargetModel != targets.LongContextTarget || d.CacheRebind != 0 {
		t.Fatalf("unbound oversize: %+v", d)
	}
}

// TestReDecide walks the §10-3 re-decision table: deep never re-routes
// (blacklist), background has a single in-plan target, routine falls back
// between its aliases.
func TestReDecide(t *testing.T) {
	targets := DefaultTargets()

	deep := Decide(EntrypointDeep, Request{Thinking: true}, nil, targets)
	if _, ok := ReDecide(deep, targets, "glm-5.4"); ok {
		t.Fatal("deep must never re-route on cooldown")
	}
	bg := Decide(EntrypointBG, Request{}, nil, targets)
	if _, ok := ReDecide(bg, targets, "glm-5.3-flash"); ok {
		t.Fatal("background has no alternative in-plan target")
	}
	rt := Decide(EntrypointAuto, Request{}, nil, targets)
	nd, ok := ReDecide(rt, targets, "glm-5.3-flash")
	if !ok || nd.TargetModel != targets.LongContextTarget {
		t.Fatalf("routine fallback: ok=%v %+v", ok, nd)
	}
	if !contains(nd.MatchedRule, "/redecide") || !contains(nd.Reason, "re-decided") {
		t.Fatalf("redecide not annotated: %+v", nd)
	}
	// Long-context target cooling: fall back to the base routine alias.
	rtLong := Decide(EntrypointAuto, Request{ContextChars: LongContextTokens * 8}, nil, targets)
	nd, ok = ReDecide(rtLong, targets, targets.LongContextTarget)
	if !ok || nd.TargetModel != targets.Routine {
		t.Fatalf("long-context fallback: ok=%v %+v", ok, nd)
	}
}
