package ops

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
)

// pageCommands is the one block of commands in the page at path that holds has,
// with what stands in for each <...> in it.
func pageCommands(t *testing.T, path, has string, for_ map[string]string) string {
	t.Helper()
	doc, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, block := range strings.Split(string(doc), "\n\n") {
		lines := strings.Split(block, "\n")
		by := lines[0][:len(lines[0])-len(strings.TrimLeft(lines[0], " "))]
		if len(by) < 4 || !strings.Contains(block, has) {
			continue
		}
		for i := range lines {
			lines[i] = strings.TrimPrefix(lines[i], by)
		}
		found = append(found, strings.Join(lines, "\n"))
	}
	if len(found) != 1 {
		t.Fatalf("%d blocks of commands with %q, want one", len(found), has)
	}
	for what, is := range for_ {
		if strings.Count(found[0], what) != 1 {
			t.Fatalf("%s isn't there once in\n%s", what, found[0])
		}
		found[0] = strings.Replace(found[0], what, is, 1)
	}
	if left := regexp.MustCompile(`<[a-z][^>\n]*>`).FindString(found[0]); left != "" {
		t.Fatalf("nothing stands in for %s", left)
	}
	return found[0] + "\n"
}

// standInCarlos is `/opt/carlos/carlos ops allow-start` on a box of the test's.
func standInCarlos(args []string) int {
	if len(args) < 2 || args[0] != "ops" || args[1] != "allow-start" {
		return 9
	}
	return allowStart{Cfg: &activator.Config{Bucket: rsBucket, Region: "us-east-1", Prefix: "hib"}, Out: os.Stdout, Err: os.Stderr,
		Free: func(string) (uint64, error) { return 1 << 40, nil }, Check: lease.CheckDBContext}.run(context.Background(), args[2:])
}

// standInAWS is `aws` for the page's one command. $AWS_BREAKS is what goes
// wrong in it. As the real one, it copies nothing from a folder that isn't
// there, and doesn't mind.
func standInAWS(args []string) int {
	breaks := os.Getenv("AWS_BREAKS")
	fail := func(err any) int { fmt.Fprintln(os.Stderr, err); return 1 }
	if len(args) != 7 || strings.Join(args[:5], " ") != "s3 cp --recursive --copy-props metadata-directive" {
		return 9
	}
	bucket, from, _ := strings.Cut(strings.TrimPrefix(args[5], "s3://"), "/")
	to, ok := strings.CutPrefix(args[6], "s3://"+bucket+"/")
	if !ok || !strings.HasSuffix(from, "/") || !strings.HasSuffix(to, "/") {
		return 9
	}
	ctx, c := context.Background(), awss3.New(awss3.Options{Region: "us-east-1", BaseEndpoint: aws.String(os.Getenv("CARLOS_S3_ENDPOINT")), UsePathStyle: true,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "test-key", SecretAccessKey: "test-secret"}, nil
		})})
	out, err := c.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{Bucket: &bucket, Prefix: &from})
	if err != nil || aws.ToBool(out.IsTruncated) {
		return fail(cmp.Or(err, errors.New("more than one page")))
	}
	for i, f := range out.Contents {
		if breaks == "the copy stops half way" && i == 2 {
			return fail(breaks)
		}
		if breaks == "a file isn't copied" && i == 2 {
			continue
		}
		if _, err := c.CopyObject(ctx, &awss3.CopyObjectInput{Bucket: &bucket, Key: aws.String(to + strings.TrimPrefix(*f.Key, from)), CopySource: aws.String(bucket + "/" + *f.Key)}); err != nil {
			return fail(err)
		}
	}
	return 0
}

// shell is a person's shell on a box, going down a page.
type shell struct {
	r      *allowRun
	bin    string
	dir    string // theirs
	vars   string // what it keeps from the blocks before
	breaks string
}

func newShell(r *allowRun) *shell {
	sh := &shell{r: r, bin: r.t.TempDir(), dir: r.t.TempDir()}
	self, err := os.Executable()
	if err != nil {
		r.t.Fatal(err)
	}
	for _, name := range []string{"aws", "carlos"} {
		sh.has(name, `STAND_IN=`+name+` exec "`+self+`" "$@"`)
	}
	return sh
}

func (sh *shell) has(name, is string) {
	sh.r.t.Helper()
	if err := os.WriteFile(filepath.Join(sh.bin, name), []byte("#!/bin/bash\n"+is+"\n"), 0o755); err != nil {
		sh.r.t.Fatal(err)
	}
}

// run runs a block as a person's shell does: without -e, so that a block has to
// stop by itself.
func (sh *shell) run(commands string) string {
	sh.r.t.Helper()
	keep := filepath.Join(sh.dir, "vars")
	c := exec.CommandContext(sh.r.t.Context(), "/bin/bash", "-c", "trap 'declare -p HOST BACKUP BUCKET FOLDER ASIDE SNAPSHOT KEY MARK > "+keep+" 2>/dev/null; exit 0' EXIT\n"+
		sh.vars+strings.ReplaceAll(commands, "/opt/carlos/carlos", filepath.Join(sh.bin, "carlos")))
	c.Dir, c.Env = sh.dir, append(os.Environ(), "PATH="+sh.bin+":"+os.Getenv("PATH"), "AWS_BREAKS="+sh.breaks, "AWS_ENDPOINT_URL="+os.Getenv("CARLOS_S3_ENDPOINT"), "AWS_REGION=us-east-1")
	out, err := c.CombinedOutput()
	if err != nil {
		sh.r.t.Fatalf("%v\n%s\n%s", err, commands, out)
	}
	vars, err := os.ReadFile(keep)
	if err != nil {
		sh.r.t.Fatal(err)
	}
	sh.vars = string(vars)
	return string(out)
}

// copyAside is what the page has an operator do.
func (sh *shell) copyAside(host string) string {
	sh.r.t.Helper()
	return sh.run(pageCommands(sh.r.t, "../../docs/refused-backup-runbook.md", "--copy", map[string]string{"<host>": host}))
}

// The page's commands as they are printed: the copy is whole when all is well,
// and never said to be when it isn't.
func TestTheRunbooksCopy(t *testing.T) {
	for breaks, host := range map[string]string{"": hgHost, "the lock changes": hgHost, "the copy stops half way": hgHost, "a file isn't copied": hgHost, "another name": "shpo.example.com"} {
		sh := newShell(newAllowRun(t, true))
		sh.breaks = breaks
		if breaks == "the lock changes" {
			sh.r.putMarker(hafresh.Marker{Settled: true, At: nine})
		}
		before := strings.Count(sh.r.m.Snapshot(), "set-aside/")
		said := sh.copyAside(host)
		if whole := strings.Contains(said, "the copy is whole: "); whole != (breaks == "" || breaks == "the lock changes") {
			t.Errorf("%q: %s", breaks, said)
		}
		if breaks == "the lock changes" && !regexp.MustCompile(`set-aside/\S*/lock\.json`).MatchString(sh.r.m.Snapshot()) {
			t.Errorf("the lock file isn't in the copy:\n%s", sh.r.m.Snapshot())
		}
		if n := strings.Count(sh.r.m.Snapshot(), "set-aside/"); breaks == "another name" && n != before || breaks == "" && n == before {
			t.Errorf("%q: %d files aside, and there were %d", breaks, n, before)
		}
		if breaks == "" && !strings.Contains(said, "Call the platform's engineers") {
			t.Errorf("it doesn't say what to do next:\n%s", said)
		}
	}
}
