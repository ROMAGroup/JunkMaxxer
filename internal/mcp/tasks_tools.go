package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"junkmaxxer/internal/advise"
	"junkmaxxer/internal/agent"
	"junkmaxxer/internal/chunk"
	"junkmaxxer/internal/control"
	"junkmaxxer/internal/coord"
	"junkmaxxer/internal/judge"
	"junkmaxxer/internal/lab"
	"junkmaxxer/internal/planner"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/task"
	"junkmaxxer/internal/work"
)

// agentTaskTools are safe for agents: they plan, coordinate, and work in their own area.
func agentTaskTools() []tool {
	return []tool{
		{
			Name:        "jm_lab_list",
			Description: "Programs set up for optimization on this machine (lab targets): name, folder, workload command, and whether a stored profile exists. Read-only.",
			InputSchema: schema(map[string]any{}),
			run:         runLabList,
		},
		{
			Name:        "jm_lab_profile",
			Description: "The measured profile of a lab target: timings and a list of its inefficiencies on this hardware, each with the mechanism and changes worth trying. Returns the stored profile; with refresh=true it re-measures (about six runs of the workload, so it takes that long).",
			InputSchema: schema(map[string]any{
				"name":    prop("string", "target name"),
				"refresh": prop("boolean", "measure again instead of returning the stored profile"),
			}, "name"),
			run: runLabProfile,
		},
		{
			Name:        "jm_lab_try",
			Description: "Have JunkMaxxer judge one optimization. Make your change in a COPY of the target's folder (never in place) and pass that copy as dir, and/or pass settings as env. JunkMaxxer runs the operator's check on it, then times it against the baseline, interleaved, stopping as soon as the answer is clear. Returns faster / slower / no-difference / broken with the run times and a signed record. You do not report the speed yourself: this tool's verdict is the result. A variant whose output differs from the baseline's (when the target requires the same output) is broken, however fast.",
			InputSchema: schema(map[string]any{
				"name":  prop("string", "target name"),
				"label": prop("string", "short name for this idea (letters, digits, - and _)"),
				"dir":   prop("string", "absolute path of your modified copy of the program"),
				"env":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "KEY=VALUE settings for the variant's runs"},
				"agent": prop("string", "your agent name, recorded with the result"),
			}, "name", "label"),
			run: runLabTry,
		},
		{
			Name:        "jm_advise",
			Description: "Start here when asked to make a program faster. Returns (1) context: everything JunkMaxxer has measured about a lab target (this machine, its situation now, the target's profile and inefficiencies, every past experiment and its verdict) and a survey of its files, with private paths and credentials removed; (2) advice: what to change, in two lists. software = changes to the program that help every user on every machine. hardware = settings that fit it to this machine only. Each item has the mechanism, the exact change, how to verify it and how to undo it. Advice is hypotheses: make a software change in a copy and have jm_lab_try judge it. Read-only: calls no model and runs nothing. TARGET in the context is the target's folder (jm_lab_list gives its path).",
			InputSchema: schema(map[string]any{
				"name":    prop("string", "target name (see jm_lab_list)"),
				"full":    prop("boolean", "include the excerpts of the target's build files in the context (larger)"),
				"include": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "files in the target's folder to include in full (bounded), relative paths"},
			}, "name"),
			run: runAdvise,
		},
		{
			Name:        "jm_plan",
			Description: "Check whether a task can run on this machine under policy.json. Returns blockers, notes and advice. Runs nothing.",
			InputSchema: schema(map[string]any{"manifest": manifestSchema()}, "manifest"),
			run:         runPlan,
		},
		{
			Name:        "jm_work_new",
			Description: "Create an experiment area under JM_WORK (must be set and outside the grading home). Areas are protected by default; mark disposable only when safe to clean.",
			InputSchema: schema(map[string]any{
				"name":       prop("string", "area name"),
				"owner":      prop("string", "agent creating the area"),
				"purpose":    prop("string", "what the experiment is for"),
				"disposable": prop("boolean", "allow this area to be cleaned later (default false: protected)"),
			}, "name"),
			run: runWorkNew,
		},
		{
			Name:        "jm_queue_add",
			Description: "Add an item to the shared task queue. depends_on lists item ids that must be done first.",
			InputSchema: schema(map[string]any{
				"id":           prop("string", "item id"),
				"title":        prop("string", "what the item is"),
				"depends_on":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"max_attempts": prop("integer", "lease losses before the item fails (default 3)"),
			}, "id"),
			run: runQueueAdd,
		},
		{
			Name:        "jm_queue_claim",
			Description: "Claim the next runnable queue item for an agent, under a lease. Returns null when nothing is runnable.",
			InputSchema: schema(map[string]any{
				"agent":       prop("string", "your agent name"),
				"ttl_minutes": prop("integer", "lease length (default 15)"),
			}, "agent"),
			run: runQueueClaim,
		},
		{
			Name:        "jm_queue_heartbeat",
			Description: "Extend the lease on an item you hold. Do this during long work, or the item is handed to someone else.",
			InputSchema: schema(map[string]any{
				"id":          prop("string", "item id"),
				"agent":       prop("string", "your agent name"),
				"ttl_minutes": prop("integer", "new lease length (default 15)"),
			}, "id", "agent"),
			run: runQueueHeartbeat,
		},
		{
			Name:        "jm_queue_done",
			Description: "Mark an item you hold as done, with a short result.",
			InputSchema: schema(map[string]any{
				"id":     prop("string", "item id"),
				"agent":  prop("string", "your agent name"),
				"result": prop("string", "what was produced"),
			}, "id", "agent"),
			run: runQueueDone,
		},
		{
			Name:        "jm_queue_fail",
			Description: "Give up an item you hold. It goes back to the queue while it has attempts left.",
			InputSchema: schema(map[string]any{
				"id":     prop("string", "item id"),
				"agent":  prop("string", "your agent name"),
				"reason": prop("string", "why it failed"),
			}, "id", "agent"),
			run: runQueueFail,
		},
		{
			Name:        "jm_queue_list",
			Description: "List all queue items with their state and owner.",
			InputSchema: schema(nil),
			run:         runQueueList,
		},
		{
			Name:        "jm_msg_send",
			Description: "Send a message to another agent, or to everyone with to = \"*\".",
			InputSchema: schema(map[string]any{
				"from":  prop("string", "your agent name"),
				"to":    prop("string", "recipient agent name, or \"*\""),
				"topic": prop("string", "short topic"),
				"body":  prop("string", "message text (up to 16 KB with the topic)"),
			}, "from", "to", "body"),
			run: runMsgSend,
		},
		{
			Name:        "jm_msg_read",
			Description: "Read messages addressed to you (or to everyone) that you haven't read yet.",
			InputSchema: schema(map[string]any{
				"agent": prop("string", "your agent name"),
				"limit": prop("integer", "most messages to return (default 50)"),
			}, "agent"),
			run: runMsgRead,
		},
	}
}

// operatorTaskTools run work and delete files. Only the harness may use them.
func operatorTaskTools() []tool {
	return []tool{
		{
			Name:        "jm_advise_ask",
			Description: "Operator only. Have JunkMaxxer's configured agent write advice for a lab target from its measurements and a survey of its code, and store it (one call from the agent's daily limit; if the agent is off, the built-in rules; if it fails, its earlier advice, or the rules when there is none). Returns the advice. jm_advise reads it back without a model call.",
			InputSchema: schema(map[string]any{
				"name":    prop("string", "target name"),
				"include": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "files in the target's folder to show the agent, relative paths"},
			}, "name"),
			run: runAdviseAsk,
		},
		{
			Name:        "jm_run",
			Description: "Operator only. Check a task, then run it chunk by chunk if it's feasible. Resumes finished chunks.",
			InputSchema: schema(map[string]any{
				"manifest": manifestSchema(),
				"force":    prop("boolean", "take over a run lock left by a crashed run"),
			}, "manifest"),
			run: runTask,
		},
		{
			Name:        "jm_clean",
			Description: "Operator only. Dry run by default. Lists removable disposable areas (and optionally finished-task scratch). To delete, pass confirm with the plan token from the dry run; nothing is removed without the exact token.",
			InputSchema: schema(map[string]any{
				"older_than_hours": prop("number", "only disposable areas untouched for at least this many hours"),
				"scratch":          prop("boolean", "also clear scratch space of finished tasks"),
				"confirm":          prop("string", "plan token from the dry run; required to actually delete"),
			}),
			run: runClean,
		},
	}
}

func manifestSchema() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": "Task manifest: id, source, split (files|bytes|none), chunk_mb, output_ratio, output_dir, mem_mb, throughput_mb_s, deadline_hours, timeout_sec, command, reduce",
	}
}

// decodeManifest reads a manifest object with the same strictness as the CLI: unknown fields are errors.
func decodeManifest(args json.RawMessage) (task.Manifest, error) {
	var p struct {
		Manifest json.RawMessage `json:"manifest"`
	}
	if err := decode(args, &p); err != nil {
		return task.Manifest{}, err
	}
	if len(p.Manifest) == 0 {
		return task.Manifest{}, errors.New("manifest is required")
	}
	var m task.Manifest
	dec := json.NewDecoder(bytes.NewReader(p.Manifest))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, err
	}
	return m, m.Prepare()
}

func board() (*coord.Board, error) {
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	return coord.Open(store.CoordDir(home))
}

func runPlan(args json.RawMessage) (any, error) {
	m, err := decodeManifest(args)
	if err != nil {
		return nil, err
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	v, err := planner.Assess(home, m)
	if err != nil {
		return nil, err
	}
	return map[string]any{"task": m.ID, "verdict": v}, nil
}

func runWorkNew(args json.RawMessage) (any, error) {
	var p struct {
		Name       string `json:"name"`
		Owner      string `json:"owner"`
		Purpose    string `json:"purpose"`
		Disposable bool   `json:"disposable"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	if os.Getenv("JM_WORK") == "" {
		return nil, errors.New("set JM_WORK to a directory outside the grading home before creating areas")
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	if store.Overlaps(home, work.Root(home)) {
		return nil, errors.New("JM_WORK overlaps the grading home")
	}
	protect, err := policy.ProtectedPaths(home)
	if err != nil {
		return nil, err
	}
	if err := work.CheckRoot(home, work.Root(home), protect); err != nil {
		return nil, err
	}
	dir, err := work.New(work.Root(home), p.Name, p.Owner, p.Purpose, p.Disposable, time.Now())
	if err != nil {
		return nil, err
	}
	return map[string]any{"name": p.Name, "path": dir, "disposable": p.Disposable}, nil
}

func runQueueAdd(args json.RawMessage) (any, error) {
	var p struct {
		ID          string   `json:"id"`
		Title       string   `json:"title"`
		DependsOn   []string `json:"depends_on"`
		MaxAttempts int      `json:"max_attempts"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	b, err := board()
	if err != nil {
		return nil, err
	}
	if err := b.Add(coord.Item{ID: p.ID, Title: p.Title, DependsOn: p.DependsOn, MaxAttempts: p.MaxAttempts}); err != nil {
		return nil, err
	}
	return map[string]any{"added": p.ID}, nil
}

func runQueueClaim(args json.RawMessage) (any, error) {
	var p struct {
		Agent string `json:"agent"`
		TTL   int    `json:"ttl_minutes"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	b, err := board()
	if err != nil {
		return nil, err
	}
	it, err := b.Claim(p.Agent, minutes(p.TTL))
	if err != nil {
		return nil, err
	}
	if it == nil {
		return map[string]any{"item": nil}, nil
	}
	return map[string]any{"item": it}, nil
}

func runQueueHeartbeat(args json.RawMessage) (any, error) {
	var p struct {
		ID    string `json:"id"`
		Agent string `json:"agent"`
		TTL   int    `json:"ttl_minutes"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	b, err := board()
	if err != nil {
		return nil, err
	}
	if err := b.Heartbeat(p.ID, p.Agent, minutes(p.TTL)); err != nil {
		return nil, err
	}
	return map[string]any{"extended": p.ID}, nil
}

func runQueueDone(args json.RawMessage) (any, error) {
	var p struct {
		ID     string `json:"id"`
		Agent  string `json:"agent"`
		Result string `json:"result"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	b, err := board()
	if err != nil {
		return nil, err
	}
	return map[string]any{"done": p.ID}, b.Complete(p.ID, p.Agent, p.Result)
}

func runQueueFail(args json.RawMessage) (any, error) {
	var p struct {
		ID     string `json:"id"`
		Agent  string `json:"agent"`
		Reason string `json:"reason"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	b, err := board()
	if err != nil {
		return nil, err
	}
	return map[string]any{"failed": p.ID}, b.Fail(p.ID, p.Agent, p.Reason)
}

func runQueueList(_ json.RawMessage) (any, error) {
	b, err := board()
	if err != nil {
		return nil, err
	}
	items, err := b.List()
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": items}, nil
}

func runMsgSend(args json.RawMessage) (any, error) {
	var p struct {
		From  string `json:"from"`
		To    string `json:"to"`
		Topic string `json:"topic"`
		Body  string `json:"body"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	b, err := board()
	if err != nil {
		return nil, err
	}
	seq, err := b.Send(p.From, p.To, p.Topic, p.Body)
	if err != nil {
		return nil, err
	}
	return map[string]any{"seq": seq}, nil
}

func runMsgRead(args json.RawMessage) (any, error) {
	var p struct {
		Agent string `json:"agent"`
		Limit int    `json:"limit"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	if p.Limit <= 0 {
		p.Limit = 50
	}
	b, err := board()
	if err != nil {
		return nil, err
	}
	msgs, err := b.Read(p.Agent, p.Limit)
	if err != nil {
		return nil, err
	}
	return map[string]any{"messages": msgs}, nil
}

func runTask(args json.RawMessage) (any, error) {
	m, err := decodeManifest(args)
	if err != nil {
		return nil, err
	}
	var p struct {
		Force bool `json:"force"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	v, runErr := planner.Run(home, m, chunk.Options{Force: p.Force, Log: io.Discard})
	out := map[string]any{"task": m.ID, "verdict": v, "ran": runErr == nil}
	if runErr != nil {
		out["error"] = runErr.Error()
	}
	return out, nil
}

func runClean(args json.RawMessage) (any, error) {
	var p struct {
		OlderThanHours float64 `json:"older_than_hours"`
		Scratch        bool    `json:"scratch"`
		Confirm        string  `json:"confirm"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	pol, err := policy.Load(home)
	if err != nil {
		return nil, err
	}
	opt := work.Options{
		Root:      work.Root(home),
		Tasks:     store.TasksDir(home),
		Scratch:   p.Scratch,
		OlderThan: time.Duration(p.OlderThanHours * float64(time.Hour)),
		Now:       time.Now(),
		Protect:   pol.Protect,
		Home:      home,
	}
	if p.Confirm == "" {
		plan, err := work.Build(opt)
		if err != nil {
			return nil, err
		}
		return map[string]any{"plan": plan, "applied": false}, nil
	}
	plan, err := work.Apply(opt, p.Confirm)
	if err != nil {
		return nil, err
	}
	return map[string]any{"plan": plan, "applied": true}, nil
}

func minutes(n int) time.Duration {
	if n <= 0 {
		n = 15
	}
	return time.Duration(n) * time.Minute
}

func runAdvise(args json.RawMessage) (any, error) {
	var a struct {
		Name    string   `json:"name"`
		Full    bool     `json:"full"`
		Include []string `json:"include"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	t, err := lab.Load(home, a.Name)
	if err != nil {
		return nil, err
	}
	c, err := advise.Pack(home, t, a.Include)
	if err != nil {
		return nil, errors.New(scrub(err.Error(), home))
	}
	if !a.Full && len(a.Include) == 0 {
		c.Code.Excerpts = nil
	}
	// Stored advice if there is any (it may be an agent's); otherwise the built-in rules, fresh.
	// No model is called from here: that is the operator's decision (jm advise, jm_advise_ask).
	return struct {
		Context advise.Context `json:"context"`
		Advice  advise.Advice  `json:"advice"`
	}{c, advise.Current(home, t, c)}, nil
}

func runAdviseAsk(args json.RawMessage) (any, error) {
	var a struct {
		Name    string   `json:"name"`
		Include []string `json:"include"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	t, err := lab.Load(home, a.Name)
	if err != nil {
		return nil, err
	}
	ctl, err := control.Load(home)
	if err != nil {
		return nil, err
	}
	// Never explore from here: an agent that reads files on its own is started by a person.
	adv, err := advise.Build(context.Background(), home, ctl, func(c control.Agent) (agent.Client, error) { return agent.New(c, os.Getenv) }, t,
		advise.Options{Include: a.Include, UseAgent: true})
	if err != nil {
		return nil, errors.New(scrub(err.Error(), home))
	}
	return advise.Store(home, adv)
}

func runLabList(json.RawMessage) (any, error) {
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	type row struct {
		Name     string   `json:"name"`
		Dir      string   `json:"dir"`
		Run      []string `json:"run"`
		Profiled bool     `json:"profiled"`
	}
	out := []row{}
	for _, n := range lab.Names(home) {
		t, err := lab.Load(home, n)
		if err != nil {
			continue
		}
		_, perr := lab.LoadProfile(home, n)
		out = append(out, row{Name: n, Dir: t.Dir, Run: t.Run, Profiled: perr == nil})
	}
	return out, nil
}

func runLabProfile(args json.RawMessage) (any, error) {
	var a struct {
		Name    string `json:"name"`
		Refresh bool   `json:"refresh"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	if !a.Refresh {
		return lab.LoadProfile(home, a.Name)
	}
	t, err := lab.Load(home, a.Name)
	if err != nil {
		return nil, err
	}
	l, err := judge.Lab(home)
	if err != nil {
		return nil, err
	}
	return l.ProfileTarget(t)
}

func runLabTry(args json.RawMessage) (any, error) {
	var a struct {
		Name  string   `json:"name"`
		Label string   `json:"label"`
		Dir   string   `json:"dir"`
		Env   []string `json:"env"`
		Agent string   `json:"agent"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	t, err := lab.Load(home, a.Name)
	if err != nil {
		return nil, err
	}
	by := "agent"
	if store.ValidName(a.Agent) {
		by = "agent " + a.Agent
	}
	l, err := judge.Lab(home)
	if err != nil {
		return nil, err
	}
	return l.Try(t, lab.Variant{Label: a.Label, Dir: a.Dir, Env: a.Env, By: by})
}
