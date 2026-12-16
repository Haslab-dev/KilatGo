package jobs

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrInvalidCronExpr is returned when a 5-field cron expression cannot be parsed.
var ErrInvalidCronExpr = errors.New("jobs: invalid 5-field cron expression")

type cronField struct {
	any  bool
	step int
	vals map[int]bool
}

func parseCronField(field string, minVal, maxVal int) (cronField, error) {
	field = strings.TrimSpace(field)
	if field == "*" {
		return cronField{any: true}, nil
	}
	if strings.HasPrefix(field, "*/") {
		stepStr := strings.TrimPrefix(field, "*/")
		step, err := strconv.Atoi(stepStr)
		if err != nil || step <= 0 {
			return cronField{}, ErrInvalidCronExpr
		}
		return cronField{step: step}, nil
	}
	parts := strings.Split(field, ",")
	vals := make(map[int]bool, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || n < minVal || n > maxVal {
			return cronField{}, ErrInvalidCronExpr
		}
		vals[n] = true
	}
	return cronField{vals: vals}, nil
}

func (f cronField) match(v int) bool {
	if f.any {
		return true
	}
	if f.step > 0 {
		return v%f.step == 0
	}
	return f.vals[v]
}

// CronSchedule represents a parsed 5-field cron expression (minute hour dom month dow).
type CronSchedule struct {
	minute cronField
	hour   cronField
	dom    cronField
	month  cronField
	dow    cronField
}

// ParseCron parses a standard 5-field cron expression supporting '*', '*/n',
// numbers, and comma-separated lists.
func ParseCron(expr string) (*CronSchedule, error) {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return nil, fmt.Errorf("%w: expected 5 fields, got %d", ErrInvalidCronExpr, len(fields))
	}
	minF, err := parseCronField(fields[0], 0, 59)
	if err != nil {
		return nil, err
	}
	hourF, err := parseCronField(fields[1], 0, 23)
	if err != nil {
		return nil, err
	}
	domF, err := parseCronField(fields[2], 1, 31)
	if err != nil {
		return nil, err
	}
	monF, err := parseCronField(fields[3], 1, 12)
	if err != nil {
		return nil, err
	}
	dowF, err := parseCronField(fields[4], 0, 6)
	if err != nil {
		return nil, err
	}
	return &CronSchedule{
		minute: minF,
		hour:   hourF,
		dom:    domF,
		month:  monF,
		dow:    dowF,
	}, nil
}

// Match reports whether t matches the 5-field cron schedule.
func (s *CronSchedule) Match(t time.Time) bool {
	return s.minute.match(t.Minute()) &&
		s.hour.match(t.Hour()) &&
		s.dom.match(t.Day()) &&
		s.month.match(int(t.Month())) &&
		s.dow.match(int(t.Weekday()))
}

type intervalJob struct {
	name     string
	interval time.Duration
	fn       func(ctx context.Context) error
}

type cronJob struct {
	name     string
	schedule *CronSchedule
	fn       func(ctx context.Context) error
	lastMin  int64
}

// Cron schedules periodic tasks by fixed interval or 5-field cron expression.
// If constructed with a Queue, tasks are also registered and dispatched via the Queue.
type Cron struct {
	queue *Queue

	mu           sync.Mutex
	intervalJobs []intervalJob
	cronJobs     []*cronJob
	started      bool
}

// NewCron creates a new Cron scheduler. An optional Queue may be provided to
// execute scheduled tasks on the worker pool.
func NewCron(q ...*Queue) *Cron {
	var queue *Queue
	if len(q) > 0 {
		queue = q[0]
	}
	return &Cron{queue: queue}
}

// Every registers a function to run at a fixed interval.
func (c *Cron) Every(interval time.Duration, name string, fn func(ctx context.Context) error) error {
	if interval <= 0 {
		return errors.New("jobs: interval must be positive")
	}
	if fn == nil {
		return errors.New("jobs: cron handler cannot be nil")
	}
	c.mu.Lock()
	c.intervalJobs = append(c.intervalJobs, intervalJob{name: name, interval: interval, fn: fn})
	c.mu.Unlock()
	if c.queue != nil {
		c.queue.Register("cron:"+name, func(ctx context.Context, _ []byte) error {
			return fn(ctx)
		})
	}
	return nil
}

// Schedule registers a function using a 5-field cron expression.
func (c *Cron) Schedule(expr string, name string, fn func(ctx context.Context) error) error {
	if fn == nil {
		return errors.New("jobs: cron handler cannot be nil")
	}
	sched, err := ParseCron(expr)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.cronJobs = append(c.cronJobs, &cronJob{name: name, schedule: sched, fn: fn, lastMin: -1})
	c.mu.Unlock()
	if c.queue != nil {
		c.queue.Register("cron:"+name, func(ctx context.Context, _ []byte) error {
			return fn(ctx)
		})
	}
	return nil
}

// Start begins executing registered interval and cron jobs until ctx is cancelled.
func (c *Cron) Start(ctx context.Context) {
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return
	}
	c.started = true
	intervals := append([]intervalJob(nil), c.intervalJobs...)
	crons := append([]*cronJob(nil), c.cronJobs...)
	c.mu.Unlock()

	for _, ij := range intervals {
		job := ij
		go func() {
			ticker := time.NewTicker(job.interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					c.dispatch(ctx, job.name, job.fn)
				}
			}
		}()
	}

	if len(crons) > 0 {
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case now := <-ticker.C:
					minKey := now.Unix() / 60
					for _, cj := range crons {
						if cj.lastMin == minKey {
							continue
						}
						if cj.schedule.Match(now) {
							cj.lastMin = minKey
							c.dispatch(ctx, cj.name, cj.fn)
						}
					}
				}
			}
		}()
	}
}

func (c *Cron) dispatch(ctx context.Context, name string, fn func(ctx context.Context) error) {
	if c.queue != nil {
		_ = c.queue.Enqueue("cron:"+name, nil)
		return
	}
	go func() {
		_ = fn(ctx)
	}()
}
