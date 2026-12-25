package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Config is the worker's JSON config file. String values may contain
// ${NAME}, which is replaced with the environment variable NAME when the file
// is loaded, so secrets can stay in the environment.
type Config struct {
	// Repo is the repository to work on, as "owner/name".
	Repo string `json:"repo"`
	// Name names this worker in claims and comments. Give every worker its
	// own.
	Name string `json:"name"`
	// Broker hands out the worker's own GitHub tokens, of the agent App.
	Broker Broker `json:"broker"`
	// Agent and Reviewer are the logins of the two GitHub Apps, such as
	// "fc-agent[bot]".
	Agent    string `json:"agent"`
	Reviewer string `json:"reviewer"`
	// Maintainers are the logins of people in the project, besides the
	// repository's owner, organization members and collaborators. The Apps
	// see a private organization member as outside the project, so list
	// such members here.
	Maintainers []string `json:"maintainers"`
	// Apps are the logins of other GitHub Apps, such as
	// "github-actions[bot]", whose issues count as the project's own. The
	// label merge-first counts on an issue that such an App opens with it.
	Apps []string `json:"apps"`
	// Jobs holds how to run each job: "work", "continue", "fix", "review"
	// and "triage".
	Jobs map[string]Job `json:"jobs"`
	// Prompts, if set, is a git repository that holds the prompts. Each
	// job's Prompt is then a path in it.
	Prompts *Prompts `json:"prompts"`
	// IdleRounds is how many rounds in a row that change nothing an item
	// may have before the worker labels it needs-human. Default 3.
	IdleRounds int `json:"idle_rounds"`
	// MaxRounds is how many rounds of any job an item may have before the
	// worker labels it needs-human. Both limits count from when the item
	// was last labelled needs-human. Default 20.
	MaxRounds int `json:"max_rounds"`
	// Poll is how long to wait when there is nothing to do, and after an
	// error, give or take a quarter at random. Default 2m.
	Poll duration `json:"poll"`
	// RateReserve is how much of GitHub's GraphQL and REST rate limits to
	// leave for the jobs that are running: the worker waits while fewer
	// points or requests remain. Default 1000; 1 turns the check off.
	RateReserve int `json:"rate_reserve"`
	// MergeFirstLimit is how long a pull request labelled merge-first
	// holds the others back from the merge queue, from when the label was
	// added. For one that closes an issue with the label, it is from when
	// the pull request was ready for review, or from when the issue got
	// the label if that was later. Default 4h.
	MergeFirstLimit duration `json:"merge_first_limit"`
	// Desk, if set, is a desk that follows the repository: a service that
	// keeps a copy of the open issues and pull requests and answers surveys
	// from it. The worker then surveys from the desk, which costs nothing
	// of GitHub's rate limits, and from GitHub only when the desk does not
	// answer or its answer is old.
	Desk *Desk `json:"desk"`
	// Logs is a directory for the jobs' output: each job's standard output
	// goes to a file of its own there, which the worker never deletes.
	// Without it, jobs' output goes to the worker's own.
	Logs string `json:"logs"`
	// FreeDisk, if set, keeps the worker from starting a job while a file
	// system is short of space.
	FreeDisk *FreeDisk `json:"free_disk"`
}

// FreeDisk is a directory and the space that its file system must have
// free for the worker to look for a job. While it has less, or the
// directory cannot be read, the worker starts none and waits, as it does
// below rate_reserve; the jobs that are running go on. Each worker of a
// machine looks for itself, before each survey, and sees what the jobs
// have filled so far, not what they will fill. So only the number of
// workers times what a job fills holds when all start at once, as after a
// restart; less slows the filling when jobs start one after another.
type FreeDisk struct {
	// Path is an existing directory on the file system that the jobs fill,
	// such as the one that holds their containers.
	Path string `json:"path"`
	// GB is how many gigabytes, of 10^9 bytes, must be free there for a
	// user without privileges, as the "Avail" of df counts them.
	GB int `json:"gb"`
}

// Broker is a hive-broker and a client token for it.
type Broker struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

// Desk is a desk and a client token for it.
type Desk struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

// Prompts is a git repository that holds the prompts.
type Prompts struct {
	// Repo is its URL, which git can fetch with the credentials of the
	// user the worker runs as, such as https://github.com/owner/name.
	Repo string `json:"repo"`
	// Ref is the branch to follow. Default "main".
	Ref string `json:"ref"`
	// Refresh is how long the worker uses a commit it fetched before it
	// fetches again, which it does before it claims an item. Default 1m.
	Refresh duration `json:"refresh"`
}

// Job is how to run one kind of job.
type Job struct {
	// Prompt is the path of the prompt, a Go text/template: a file, or a
	// path in the prompts repository if the config names one.
	Prompt string `json:"prompt"`
	// Command runs the job. Each "{prompt}" in it is replaced with the
	// path of the rendered prompt.
	Command []string `json:"command"`
	// Timeout stops a job that takes longer.
	Timeout duration `json:"timeout"`
	// Limit, if set, is how long the command gives its agent before it
	// stops it by itself, as a container with a timeout of its own does.
	// It is at most Timeout. The prompt's Deadline is the job's start plus
	// Limit. Default: Timeout.
	Limit duration `json:"limit"`
}

// limit is how long the job's agent has.
func (j Job) limit() time.Duration {
	if j.Limit.Duration > 0 {
		return j.Limit.Duration
	}
	return j.Timeout.Duration
}

var jobNames = []string{"work", "continue", "fix", "review", "triage"}

// duration is a time.Duration written as a string, such as "90m".
type duration struct{ time.Duration }

func (d *duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	d.Duration = v
	return err
}

func loadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.expandEnv(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// expandEnv replaces ${NAME} in every string value. An unset or empty
// variable is an error, so a missing secret is caught at startup.
func (c *Config) expandEnv() error {
	var missing []string
	expand := func(s *string) {
		*s = envRef.ReplaceAllStringFunc(*s, func(ref string) string {
			name := ref[2 : len(ref)-1]
			v := os.Getenv(name)
			if v == "" {
				missing = append(missing, name)
			}
			return v
		})
	}
	for _, s := range []*string{&c.Repo, &c.Name, &c.Broker.URL, &c.Broker.Token, &c.Agent, &c.Reviewer, &c.Logs} {
		expand(s)
	}
	for i := range c.Maintainers {
		expand(&c.Maintainers[i])
	}
	for i := range c.Apps {
		expand(&c.Apps[i])
	}
	if c.Desk != nil {
		expand(&c.Desk.URL)
		expand(&c.Desk.Token)
	}
	if c.FreeDisk != nil {
		expand(&c.FreeDisk.Path)
	}
	if c.Prompts != nil {
		expand(&c.Prompts.Repo)
		expand(&c.Prompts.Ref)
	}
	for name, j := range c.Jobs {
		expand(&j.Prompt)
		for i := range j.Command {
			expand(&j.Command[i])
		}
		c.Jobs[name] = j
	}
	if len(missing) > 0 {
		return fmt.Errorf("unset or empty environment variables: %s", strings.Join(missing, ", "))
	}
	return nil
}

func (c *Config) validate() error {
	if !repoName.MatchString(c.Repo) {
		return errors.New(`repo must be "owner/name"`)
	}
	if !workerName.MatchString(c.Name) {
		return errors.New("name must start with an ASCII letter or digit and contain only ASCII letters, digits, '.', '_' and '-'")
	}
	if c.Broker.URL == "" || c.Broker.Token == "" {
		return errors.New("broker: url and token are required")
	}
	c.Broker.URL = strings.TrimSuffix(c.Broker.URL, "/")
	if c.Agent == "" || c.Reviewer == "" {
		return errors.New("agent and reviewer are required")
	}
	if c.Agent == c.Reviewer {
		return errors.New("agent and reviewer must be different Apps, since an author cannot approve its own pull request")
	}
	if d := c.Desk; d != nil {
		if d.URL == "" || d.Token == "" {
			return errors.New("desk: url and token are required")
		}
		d.URL = strings.TrimSuffix(d.URL, "/")
	}
	if d := c.FreeDisk; d != nil {
		if !filepath.IsAbs(d.Path) || d.GB <= 0 {
			return errors.New("free_disk: an absolute path and a positive gb are required")
		}
	}
	for _, m := range c.Maintainers {
		if !login.MatchString(m) {
			return fmt.Errorf("maintainers: %q is not a person's login", m)
		}
	}
	for _, a := range c.Apps {
		if !appLogin.MatchString(a) {
			return fmt.Errorf(`apps: %q is not an App's login, such as "github-actions[bot]"`, a)
		}
	}
	for name, j := range c.Jobs {
		if !slices.Contains(jobNames, name) {
			return fmt.Errorf("jobs: unknown job %q", name)
		}
		if j.Prompt == "" || len(j.Command) == 0 || j.Timeout.Duration <= 0 {
			return fmt.Errorf("jobs: %s: prompt, command and timeout are required", name)
		}
		if !slices.ContainsFunc(j.Command, func(a string) bool { return strings.Contains(a, "{prompt}") }) {
			return fmt.Errorf("jobs: %s: command does not use {prompt}", name)
		}
		if j.Limit.Duration < 0 || j.Limit.Duration > j.Timeout.Duration {
			return fmt.Errorf("jobs: %s: limit must be between 0 and timeout", name)
		}
	}
	for _, name := range jobNames {
		if _, ok := c.Jobs[name]; !ok {
			return fmt.Errorf("jobs: %s is missing", name)
		}
	}
	if p := c.Prompts; p != nil {
		if p.Repo == "" {
			return errors.New("prompts: repo is required")
		}
		if strings.HasPrefix(p.Repo, "-") || strings.HasPrefix(p.Ref, "-") || strings.ContainsAny(p.Ref, ":*?[\\ ") {
			return errors.New("prompts: repo and ref must not start with '-', and ref must be a branch, tag or commit")
		}
		if p.Ref == "" {
			p.Ref = "main"
		}
		if p.Refresh.Duration == 0 {
			p.Refresh.Duration = time.Minute
		}
		if p.Refresh.Duration < 0 {
			return errors.New("prompts: refresh must not be negative")
		}
		for name, j := range c.Jobs {
			if !filepath.IsLocal(j.Prompt) || filepath.Clean(j.Prompt) == "." {
				return fmt.Errorf("jobs: %s: prompt must be a path in the prompts repository, such as work.md", name)
			}
			j.Prompt = filepath.ToSlash(filepath.Clean(j.Prompt))
			c.Jobs[name] = j
		}
	}
	if c.IdleRounds == 0 {
		c.IdleRounds = 3
	}
	if c.MaxRounds == 0 {
		c.MaxRounds = 20
	}
	if c.Poll.Duration == 0 {
		c.Poll.Duration = 2 * time.Minute
	}
	if c.RateReserve == 0 {
		c.RateReserve = 1000
	}
	if c.MergeFirstLimit.Duration == 0 {
		c.MergeFirstLimit.Duration = 4 * time.Hour
	}
	if c.IdleRounds < 0 || c.MaxRounds < 0 || c.Poll.Duration < 0 || c.RateReserve < 0 || c.MergeFirstLimit.Duration < 0 {
		return errors.New("idle_rounds, max_rounds, poll, rate_reserve and merge_first_limit must not be negative")
	}
	return nil
}

var (
	repoName   = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	workerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	login      = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
	appLogin   = regexp.MustCompile(`^[A-Za-z0-9-]+\[bot\]$`)
)
