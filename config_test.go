package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const testConfig = `{
  "repo": "o/r",
  "name": "w1",
  "broker": {"url": "http://broker:8080/", "token": "${TEST_BROKER_TOKEN}"},
  "agent": "fc-agent[bot]",
  "reviewer": "fc-reviewer[bot]",
  "jobs": {
    "work":   {"prompt": "work.md",   "command": ["run", "{prompt}"], "timeout": "90m", "limit": "85m"},
    "continue": {"prompt": "continue.md", "command": ["run", "{prompt}"], "timeout": "90m"},
    "fix":    {"prompt": "fix.md",    "command": ["run", "{prompt}"], "timeout": "90m"},
    "review": {"prompt": "review.md", "command": ["run", "--prompt={prompt}"], "timeout": "30m"},
    "triage": {"prompt": "triage.md", "command": ["run", "{prompt}"], "timeout": "10m"}
  }
}`

func writeConfig(t *testing.T, s string) string {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadConfig(t *testing.T) {
	t.Setenv("TEST_BROKER_TOKEN", "secret")
	c, err := loadConfig(writeConfig(t, testConfig))
	if err != nil {
		t.Fatal(err)
	}
	if c.Broker.Token != "secret" || c.Broker.URL != "http://broker:8080" {
		t.Errorf("broker %+v", c.Broker)
	}
	if c.Jobs["review"].Timeout.Duration != 30*time.Minute {
		t.Errorf("review timeout %v", c.Jobs["review"].Timeout)
	}
	if w, k := c.Jobs["work"], c.Jobs["continue"]; w.limit() != 85*time.Minute || k.limit() != 90*time.Minute {
		t.Errorf("limits %v and %v, want the work job's own and the continue job's timeout", w.limit(), k.limit())
	}
	if c.IdleRounds != 3 || c.MaxRounds != 20 || c.Poll.Duration != 2*time.Minute || c.Logs != "" || c.RateReserve != 1000 || c.MergeFirstLimit.Duration != 4*time.Hour {
		t.Errorf("defaults %d %d %v %q %d %v", c.IdleRounds, c.MaxRounds, c.Poll, c.Logs, c.RateReserve, c.MergeFirstLimit)
	}

	t.Setenv("TEST_MAINTAINER", "bob")
	c, err = loadConfig(writeConfig(t, strings.Replace(testConfig, `"name": "w1"`, `"name": "w1", "maintainers": ["alice", "${TEST_MAINTAINER}"]`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.Maintainers, []string{"alice", "bob"}) {
		t.Errorf("maintainers %q", c.Maintainers)
	}
	if c.Desk != nil {
		t.Errorf("desk %+v, want none", c.Desk)
	}

	t.Setenv("TEST_DESK_TOKEN", "desk-secret")
	c, err = loadConfig(writeConfig(t, strings.Replace(testConfig, `"name": "w1"`, `"name": "w1", "desk": {"url": "http://desk:8080/", "token": "${TEST_DESK_TOKEN}"}`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if c.Desk == nil || c.Desk.URL != "http://desk:8080" || c.Desk.Token != "desk-secret" {
		t.Errorf("desk %+v", c.Desk)
	}
}

func TestConfigPrompts(t *testing.T) {
	t.Setenv("TEST_BROKER_TOKEN", "secret")
	withPrompts := strings.Replace(testConfig, `"name": "w1"`, `"name": "w1", "prompts": {"repo": "https://example.com/p.git"}`, 1)
	c, err := loadConfig(writeConfig(t, strings.Replace(withPrompts, `"fix.md"`, `"jobs/./fix.md"`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Prompts; p.Ref != "main" || p.Refresh.Duration != time.Minute {
		t.Errorf("prompts defaults %+v", p)
	}
	if got := c.Jobs["fix"].Prompt; got != "jobs/fix.md" {
		t.Errorf("fix prompt %q, want jobs/fix.md", got)
	}
	for _, tc := range []struct{ old, new, want string }{
		{`"work.md"`, `"/etc/work.md"`, "path in the prompts repository"},
		{`"work.md"`, `"../work.md"`, "path in the prompts repository"},
		{`"work.md"`, `"."`, "path in the prompts repository"},
		{`"https://example.com/p.git"}`, `"https://example.com/p.git", "ref": "--upload-pack=x"}`, "must not start"},
		{`"https://example.com/p.git"}`, `"https://example.com/p.git", "ref": "main:x"}`, "branch, tag or commit"},
		{`"repo": "https://example.com/p.git"`, `"ref": "main"`, "prompts: repo"},
		{`"https://example.com/p.git"}`, `"https://example.com/p.git", "refresh": "-1m"}`, "refresh"},
	} {
		_, err := loadConfig(writeConfig(t, strings.Replace(withPrompts, tc.old, tc.new, 1)))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s -> %s: %v, want an error about %q", tc.old, tc.new, err, tc.want)
		}
	}
}

func TestConfigErrors(t *testing.T) {
	t.Setenv("TEST_BROKER_TOKEN", "secret")
	for _, tc := range []struct{ old, new, want string }{
		{"${TEST_BROKER_TOKEN}", "${TEST_UNSET}", "TEST_UNSET"},
		{`"o/r"`, `"r"`, "owner/name"},
		{`"fc-reviewer[bot]"`, `"fc-agent[bot]"`, "different Apps"},
		{`"--prompt={prompt}"`, `"--prompt"`, "{prompt}"},
		{`"triage"`, `"other"`, "unknown job"},
		{`"10m"`, `"ten"`, "duration"},
		{`"85m"`, `"91m"`, "limit"},
		{`"85m"`, `"-1m"`, "limit"},
		{`"name": "w1"`, `"name": "w 1"`, "name"},
		{`"repo"`, `"repository"`, "unknown field"},
		{`"name": "w1"`, `"name": "w1", "maintainers": ["fc-agent[bot]"]`, "maintainers"},
		{`"name": "w1"`, `"name": "w1", "apps": ["github-actions"]`, "apps"},
		{`"name": "w1"`, `"name": "w1", "merge_first_limit": "-1h"`, "merge_first_limit"},
		{`"name": "w1"`, `"name": "w1", "desk": {"url": "http://desk:8080"}`, "desk: url and token"},
		{`"name": "w1"`, `"name": "w1", "desk": {"token": "x"}`, "desk: url and token"},
		{`"name": "w1"`, `"name": "w1", "desk": {"url": "http://desk:8080", "token": "${TEST_UNSET}"}`, "TEST_UNSET"},
		{`"name": "w1"`, `"name": "w1", "free_disk": {"gb": 40}`, "free_disk: an absolute path"},
		{`"name": "w1"`, `"name": "w1", "free_disk": {"path": "jobs", "gb": 40}`, "free_disk: an absolute path"},
		{`"name": "w1"`, `"name": "w1", "free_disk": {"path": "/var/lib/jobs"}`, "free_disk: an absolute path"},
		{`"name": "w1"`, `"name": "w1", "free_disk": {"path": "/var/lib/jobs", "gb": -1}`, "free_disk: an absolute path"},
		{`"name": "w1"`, `"name": "w1", "free_disk": {"path": "${TEST_UNSET}", "gb": 40}`, "TEST_UNSET"},
	} {
		_, err := loadConfig(writeConfig(t, strings.Replace(testConfig, tc.old, tc.new, 1)))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s -> %s: %v, want an error about %q", tc.old, tc.new, err, tc.want)
		}
	}
}

func TestConfigFreeDisk(t *testing.T) {
	t.Setenv("TEST_BROKER_TOKEN", "secret")
	c, err := loadConfig(writeConfig(t, testConfig))
	if err != nil || c.FreeDisk != nil {
		t.Fatalf("without free_disk: %+v, error %v", c.FreeDisk, err)
	}
	t.Setenv("TEST_JOBS", "/var/lib/jobs")
	c, err = loadConfig(writeConfig(t, strings.Replace(testConfig, `"name": "w1"`, `"name": "w1", "free_disk": {"path": "${TEST_JOBS}", "gb": 40}`, 1)))
	if err != nil || c.FreeDisk == nil || *c.FreeDisk != (FreeDisk{Path: "/var/lib/jobs", GB: 40}) {
		t.Errorf("free_disk: %+v, error %v", c.FreeDisk, err)
	}
}
