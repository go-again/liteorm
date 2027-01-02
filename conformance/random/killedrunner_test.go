package random_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/migrate"
)

// killedEnv holds the work of a process of TestKilledRunner.
const killedEnv = "LITEORM_KILLED_RUNNER"

// killedJob is one move of a runner in a process of its own, which ends at a statement as if
// by kill -9: before it, while it runs or after it.
type killedJob struct {
	Backend, DSN, Ledger string
	Migs                 []migrate.Migration
	Move                 move
	When, At             int
}

func (j killedJob) String() string {
	return fmt.Sprintf("%v in a process that dies %s statement %d", j.Move, []string{"before", "during", "after"}[j.When], j.At)
}

// killer is an observer that ends its process at a statement.
type killer struct {
	job   killedJob
	count atomic.Int64
}

// dying is what a process says right before it ends itself. Its exit code doesn't tell: on
// Windows it is that of a failed test.
const dying = "dying"

func die() {
	fmt.Println(dying)
	p, err := os.FindProcess(os.Getpid())
	if err == nil {
		err = p.Kill()
	}
	if err != nil {
		panic(err)
	}
	select {}
}

func (k *killer) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	if int(k.count.Add(1)) == k.job.At {
		switch k.job.When {
		case 0:
			die()
		case 1:
			go func() { time.Sleep(300 * time.Microsecond); die() }()
		}
	}
	return ctx
}

func (k *killer) AfterQuery(context.Context, *liteorm.QueryEvent) {
	if int(k.count.Load()) == k.job.At && k.job.When == 2 {
		die()
	}
}

// do is the work of the process: it opens the database, says so, waits for a line and moves.
func (j killedJob) do(t *testing.T) error {
	ctx := context.Background()
	all := targets(t)
	tg := all[slices.IndexFunc(all, func(tg *target) bool { return tg.traits.name == j.Backend })]
	k := &killer{job: j}
	db, err := tg.dial(ctx, j.DSN, liteorm.WithObserver(k))
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.Ping(ctx); err != nil {
		return err
	}
	k.count.Store(0)
	fmt.Println("ready")
	if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
		return err
	}
	n, err := j.Move.run(ctx, db, j.Migs, migrate.WithLedgerTable(j.Ledger))
	fmt.Printf("moved %d %q\n", n, fmt.Sprint(err))
	return nil
}

// start runs the job in a process. It calls begun when that is about to move, and returns what
// the move returned, or errKilled.
func (j killedJob) start(ctx context.Context, begun func()) (n int, failed error, err error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	self, err := os.Executable()
	if err != nil {
		return 0, nil, err
	}
	text, err := json.Marshal(j)
	if err != nil {
		return 0, nil, err
	}
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestKilledRunner$")
	cmd.Env = append(os.Environ(), killedEnv+"="+string(text))
	in, err := cmd.StdinPipe()
	if err != nil {
		return 0, nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return 0, nil, err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return 0, nil, err
	}
	failed, n = errKilled, -1
	killed := false
	var said strings.Builder
	for lines := bufio.NewScanner(io.TeeReader(out, &said)); lines.Scan(); {
		switch l := lines.Text(); {
		case l == "ready":
			begun()
			if _, err := io.WriteString(in, "go\n"); err != nil {
				return 0, nil, err
			}
		case l == dying:
			killed = true
		case strings.HasPrefix(l, "moved "):
			var text string
			if _, err := fmt.Sscanf(l, "moved %d %q", &n, &text); err != nil {
				return 0, nil, err
			}
			if failed = nil; text != "<nil>" {
				failed = errors.New(text)
			}
		}
	}
	err = cmd.Wait()
	if _, ok := errors.AsType[*exec.ExitError](err); ok && killed && ctx.Err() == nil {
		err = nil
	}
	if err != nil || !strings.Contains(said.String(), "ready") {
		return 0, nil, fmt.Errorf("the process: %w\n%s%s", err, &said, &stderr)
	}
	return n, failed, nil
}

var errKilled = errors.New("the end of its process")

// runKilled makes the list and moves several times in a process that dies, down or up, alone
// or with another runner beside it.
func (r *downgrader) runKilled(ctx context.Context, in interruption, tries int, g *generator) error {
	total, err := r.setup(ctx, in, g)
	if total == 0 {
		return err
	}
	for range tries {
		if err := r.fill(ctx, in); err != nil {
			return err
		}
		start := r.newest()
		mv, target := r.pick(g, start)
		if g.chance(40) {
			mv, target, start = move{Dir: goUp}, 0, 0
			if err := r.prepare(ctx, in); err != nil {
				return err
			}
		}
		job := killedJob{Backend: r.tr.name, DSN: r.target.dsn, Ledger: r.ledger, Migs: r.migs, Move: mv, When: g.IntN(3), At: 1 + g.IntN(total)}
		other, beside := move{Dir: goUp}, g.chance(50)
		if beside && start != 0 && g.chance(60) {
			other, _ = r.pick(g, start)
		}
		if err := r.tryKilled(ctx, start, target, job, beside, other); err != nil {
			what := fmt.Sprintf("%v, from %d", job, start)
			if beside {
				what += fmt.Sprintf(", with %v beside it", other)
			}
			return fmt.Errorf("%s: %w", what, err)
		}
	}
	return nil
}

func (r *downgrader) tryKilled(ctx context.Context, start, target uint64, job killedJob, beside bool, other move) error {
	second, err := r.target.dial(ctx, r.target.dsn)
	if err != nil {
		return err
	}
	defer second.Close()
	done := make(chan error, 1)
	n, failed, err := job.start(ctx, func() {
		if beside {
			go func() {
				_, err := other.run(ctx, second, r.migs, r.opts...)
				done <- err
			}()
		}
	})
	if err != nil {
		return err
	}
	if beside {
		select {
		case err := <-done:
			if !r.mayMeet(err) {
				return fmt.Errorf("the one beside it: %w", err)
			}
		case <-time.After(time.Minute):
			return errors.New("the one beside it still waits after a minute")
		}
		if failed != nil && !errors.Is(failed, errKilled) && !strings.Contains(failed.Error(), "dirty") && !r.mayMeet(failed) {
			return fmt.Errorf("without a fault, but with %v beside it: %w", other, failed)
		}
	}
	if errors.Is(failed, errKilled) {
		r.stats[fmt.Sprintf("killed: %v %s", job.Move.Dir == goUp, []string{"before", "during", "after"}[job.When])]++
	} else {
		r.stats["lived on"]++
	}
	return r.left(ctx, second, start, job.Move, target, n, failed, beside)
}

// TestKilledRunner: a program that is killed while its runner goes down or up leaves what
// TestRandomDowngrades demands of one that is broken off, and nothing that keeps the next one
// waiting. The variables are those of TestRandom.
func TestKilledRunner(t *testing.T) {
	if text := os.Getenv(killedEnv); text != "" {
		var j killedJob
		if err := json.Unmarshal([]byte(text), &j); err != nil {
			t.Fatal(err)
		}
		if err := j.do(t); err != nil {
			t.Fatal(err)
		}
		return
	}
	eachDowngrade(t, 1, 4, func(ctx context.Context, r *downgrader, in interruption, tries int, g *generator) error {
		return r.runKilled(ctx, in, tries, g)
	})
}
