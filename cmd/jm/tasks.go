package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"junkmaxxer/internal/chunk"
	"junkmaxxer/internal/coord"
	"junkmaxxer/internal/planner"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/task"
	"junkmaxxer/internal/work"
)

func cmdPlan(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: jm plan <manifest.json>")
	}
	m, err := task.Load(args[0])
	if err != nil {
		return err
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	v, err := planner.Assess(home, m)
	if err != nil {
		return err
	}
	printVerdict(m.ID, v)
	if !v.Feasible {
		return errors.New("not feasible on this device")
	}
	return nil
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	force := fs.Bool("force", false, "take over a run lock left by a crashed run")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: jm run [-force] <manifest.json>")
	}
	m, err := task.Load(fs.Arg(0))
	if err != nil {
		return err
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	v, runErr := planner.Run(home, m, chunk.Options{Force: *force, Log: os.Stderr})
	printVerdict(m.ID, v)
	return runErr
}

func cmdClean(args []string) error {
	fs := flag.NewFlagSet("clean", flag.ContinueOnError)
	olderThan := fs.Duration("older-than", 0, "only disposable areas untouched for at least this long, e.g. 24h")
	scratch := fs.Bool("scratch", false, "also clear scratch space of finished tasks")
	confirm := fs.String("confirm", "", "token from a dry run; required to actually delete")
	if err := fs.Parse(args); err != nil {
		return err
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	p, err := policy.Load(home)
	if err != nil {
		return err
	}
	opt := work.Options{
		Root:      work.Root(home),
		Tasks:     store.TasksDir(home),
		Scratch:   *scratch,
		OlderThan: *olderThan,
		Now:       time.Now(),
		Protect:   p.Protect,
		Home:      home,
	}
	if *confirm == "" {
		plan, err := work.Build(opt)
		if err != nil {
			return err
		}
		printCleanPlan(opt.Root, plan)
		if len(plan.Items) > 0 {
			fmt.Println("nothing was removed. Re-run with -confirm", plan.Token, "to delete exactly this plan.")
		}
		return nil
	}
	plan, err := work.Apply(opt, *confirm)
	if err != nil {
		// still show what it saw, when possible
		if len(plan.Items) > 0 || plan.Token != "" {
			printCleanPlan(opt.Root, plan)
		}
		return err
	}
	printCleanPlan(opt.Root, plan)
	return nil
}

func cmdWork(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: jm work new|list|keep|disposable ...")
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	root := work.Root(home)
	switch args[0] {
	case "new":
		fs := flag.NewFlagSet("work new", flag.ContinueOnError)
		owner := fs.String("owner", "", "agent or person creating the area")
		purpose := fs.String("purpose", "", "what the experiment is for")
		disposable := fs.Bool("disposable", false, "mark this area as safe to clean later (default: protected)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 1 {
			return errors.New("usage: jm work new [-owner X] [-purpose Y] [-disposable] <name>")
		}
		protect, err := policy.ProtectedPaths(home)
		if err != nil {
			return err
		}
		if err := work.CheckRoot(home, root, protect); err != nil {
			return err
		}
		dir, err := work.New(root, fs.Arg(0), *owner, *purpose, *disposable, time.Now())
		if err != nil {
			return err
		}
		fmt.Println(dir)
	case "list":
		entries, err := work.List(root)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			fmt.Println("no experiment areas in", root)
		}
		for _, e := range entries {
			state := "protected"
			if e.Disposable {
				state = "disposable"
			}
			fmt.Printf("%-24s %-10s %10s  last used %s  %s\n", e.Name, state, task.Human(e.Bytes), e.LastUsed.Local().Format("2006-01-02 15:04"), e.Owner)
		}
	case "keep", "disposable":
		if len(args) != 2 {
			return fmt.Errorf("usage: jm work %s <name>", args[0])
		}
		return work.Mark(root, args[1], args[0] == "disposable")
	default:
		return fmt.Errorf("unknown work command %q", args[0])
	}
	return nil
}

func cmdQueue(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: jm queue add|claim|heartbeat|done|fail|list")
	}
	b, err := openBoard()
	if err != nil {
		return err
	}
	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("queue add", flag.ContinueOnError)
		id := fs.String("id", "", "item id")
		title := fs.String("title", "", "what it is")
		deps := fs.String("depends", "", "comma-separated ids that must be done first")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		var depList []string
		for _, d := range strings.Split(*deps, ",") {
			if d = strings.TrimSpace(d); d != "" {
				depList = append(depList, d)
			}
		}
		return b.Add(coord.Item{ID: *id, Title: *title, DependsOn: depList})
	case "claim":
		fs := flag.NewFlagSet("queue claim", flag.ContinueOnError)
		agent := fs.String("agent", "", "your agent name")
		ttl := fs.Duration("ttl", 15*time.Minute, "lease length")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		it, err := b.Claim(*agent, *ttl)
		if err != nil {
			return err
		}
		if it == nil {
			fmt.Println("nothing runnable")
			return nil
		}
		fmt.Printf("claimed %s (%s), attempt %d\n", it.ID, it.Title, it.Attempts)
	case "heartbeat", "done", "fail":
		fs := flag.NewFlagSet("queue "+args[0], flag.ContinueOnError)
		id := fs.String("id", "", "item id")
		agent := fs.String("agent", "", "your agent name")
		text := fs.String("text", "", "result (done) or reason (fail)")
		ttl := fs.Duration("ttl", 15*time.Minute, "new lease length (heartbeat)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		switch args[0] {
		case "heartbeat":
			return b.Heartbeat(*id, *agent, *ttl)
		case "done":
			return b.Complete(*id, *agent, *text)
		default:
			return b.Fail(*id, *agent, *text)
		}
	case "list":
		items, err := b.List()
		if err != nil {
			return err
		}
		for _, it := range items {
			fmt.Printf("%-20s %-8s owner=%-12s attempts=%d  %s\n", it.ID, it.State, it.Owner, it.Attempts, it.Title)
		}
	default:
		return fmt.Errorf("unknown queue command %q", args[0])
	}
	return nil
}

func cmdMsg(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: jm msg send|read ...")
	}
	b, err := openBoard()
	if err != nil {
		return err
	}
	switch args[0] {
	case "send":
		fs := flag.NewFlagSet("msg send", flag.ContinueOnError)
		from := fs.String("from", "", "your agent name")
		to := fs.String("to", "*", "recipient agent, or * for everyone")
		topic := fs.String("topic", "", "short topic")
		body := fs.String("body", "", "message text")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		seq, err := b.Send(*from, *to, *topic, *body)
		if err != nil {
			return err
		}
		fmt.Printf("sent #%d\n", seq)
	case "read":
		fs := flag.NewFlagSet("msg read", flag.ContinueOnError)
		as := fs.String("as", "", "your agent name")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		msgs, err := b.Read(*as, 50)
		if err != nil {
			return err
		}
		for _, m := range msgs {
			fmt.Printf("#%d %s -> %s [%s] %s\n", m.Seq, m.From, m.To, m.Topic, m.Body)
		}
		if len(msgs) == 0 {
			fmt.Println("no new messages")
		}
	default:
		return fmt.Errorf("unknown msg command %q", args[0])
	}
	return nil
}

func openBoard() (*coord.Board, error) {
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	return coord.Open(store.CoordDir(home))
}

func printVerdict(id string, v task.Verdict) {
	status := "FEASIBLE"
	if !v.Feasible {
		status = "NOT FEASIBLE"
	}
	fmt.Printf("task %s: %s\n", id, status)
	fmt.Printf("  input %s in %d chunks, outputs about %s\n", task.Human(v.InputBytes), v.Chunks, task.Human(v.OutputBytes))
	if v.JMCopyBytes > 0 {
		fmt.Printf("  data movement: jm copies about %s of input into scratch (extra IO)\n", task.Human(v.JMCopyBytes))
	}
	for _, n := range v.Notes {
		fmt.Println("  note:", n)
	}
	for _, b := range v.Blockers {
		fmt.Println("  blocker:", b)
	}
	for _, a := range v.Advice {
		fmt.Println("  advice:", a)
	}
	if v.EstimatedHours > 0 {
		if v.EstimatedHours < 1 {
			fmt.Printf("  estimated time: %.0f min\n", v.EstimatedHours*60)
		} else {
			fmt.Printf("  estimated time: %.1f h\n", v.EstimatedHours)
		}
	}
}

func printCleanPlan(root string, p work.Plan) {
	fmt.Printf("areas in %s:\n", root)
	for _, it := range p.Items {
		fmt.Printf("  %-10s %-24s %10s  %s\n", it.Kind, it.Name, task.Human(it.Bytes), it.Path)
	}
	for _, s := range p.Protected {
		fmt.Printf("  protected (skipped): %s\n", s)
	}
	for _, s := range p.Unread {
		fmt.Printf("  not fully readable (skipped): %s\n", s)
	}
	verb := "would free"
	if p.Applied {
		verb = "freed"
	}
	fmt.Printf("  %s %s from %d item(s)\n", verb, task.Human(p.Bytes), len(p.Items))
	fmt.Printf("  plan token: %s\n", p.Token)
}
