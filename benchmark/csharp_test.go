// The C# column of the cross-stack comparison: the official Beckhoff C# stack
// (Beckhoff.TwinCAT.Ads) as the client, driven against the Go router and Go
// server. The harness lives at compatibility/csharp/RouterInterop (bench mode)
// and prints one "BENCH <op> <iterations> <nanos>" line per command; this test
// builds it, runs it, parses the lines and reports the per-command numbers.
// See benchmark/README.md for the methodology and the three-stack table.
package benchmark

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// benchOps lists the commands the C# harness times, in the order it prints
// them. The test asserts the run reported every one, so a harness that dies
// partway fails instead of silently reporting a short table.
var benchOps = []string{
	"readdeviceinfo", "read", "write", "readstate", "writecontrol",
	"addnotification", "deletenotification", "readwrite", "roundtrip",
	"notificationpush",
}

// TestCSharpEndToEndBenchmark times every official ADS command end to end with
// the official C# stack as the client (C# -> Go router -> Go server) and logs
// the results. It skips when no .NET SDK is available. Like the Go baselines it
// binds the fixed benchmark ports, so do not run it concurrently with another
// test suite.
func TestCSharpEndToEndBenchmark(t *testing.T) {
	dotnet := findDotnet()
	if dotnet == "" {
		t.Skip("no .NET SDK found (looked in PATH and ~/.dotnet)")
	}
	// Build before startRouterAndServe chdirs into the router's temp dir.
	harnessDll := buildCSharpHarness(t, dotnet)

	startRouterAndServe(t)

	env := append(os.Environ(),
		"AmsRouter__LoopbackIP=127.0.0.1",
		fmt.Sprintf("AmsRouter__LoopbackPort=%d", benchRouterPort),
	)
	if root := filepath.Dir(dotnet); os.Getenv("DOTNET_ROOT") == "" {
		env = append(env, "DOTNET_ROOT="+root)
	}

	cmd := exec.Command(dotnet, harnessDll, "bench", benchNetId, strconv.Itoa(benchSrvPort))
	cmd.Env = env
	cmd.Stderr = os.Stderr // surface C# startup/protocol errors in the test log
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("c# bench: %v\n%s", err, out)
	}

	results := parseBenchLines(t, out)
	t.Logf("C# end-to-end (client -> Go router -> Go server), %d iterations/op:", results[benchOps[0]].iters)
	for _, op := range benchOps {
		r := results[op]
		usPerOp := float64(r.nanos) / float64(r.iters) / 1000.0
		t.Logf("  %-20s %8.2f us/op", r.op, usPerOp)
	}
}

// benchResult is one parsed "BENCH <op> <iterations> <nanos>" line.
type benchResult struct {
	op    string
	iters int
	nanos int64
}

// parseBenchLines parses the harness's BENCH lines, requires every expected op
// to be present, and fails on any malformed line.
func parseBenchLines(t *testing.T, out []byte) map[string]benchResult {
	t.Helper()
	results := map[string]benchResult{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "BENCH ") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 4 {
			t.Fatalf("malformed BENCH line: %q", line)
		}
		iters, err := strconv.Atoi(f[2])
		if err != nil {
			t.Fatalf("BENCH %s: bad iteration count %q: %v", f[1], f[2], err)
		}
		nanos, err := strconv.ParseInt(f[3], 10, 64)
		if err != nil {
			t.Fatalf("BENCH %s: bad nanosecond count %q: %v", f[1], f[3], err)
		}
		if iters <= 0 || nanos <= 0 {
			t.Fatalf("BENCH %s: non-positive measurement (iters=%d nanos=%d)", f[1], iters, nanos)
		}
		results[f[1]] = benchResult{op: f[1], iters: iters, nanos: nanos}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan bench output: %v", err)
	}
	for _, op := range benchOps {
		if _, ok := results[op]; !ok {
			t.Fatalf("harness did not report %q; full output:\n%s", op, out)
		}
	}
	return results
}

// findDotnet locates the dotnet binary, preferring PATH over ~/.dotnet.
func findDotnet() string {
	if p, err := exec.LookPath("dotnet"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil {
		cand := filepath.Join(home, ".dotnet", "dotnet")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return ""
}

// buildCSharpHarness copies the RouterInterop project into a temp directory,
// builds it Release and returns the path of the built RouterInterop.dll. The
// project path is relative to this package's directory.
func buildCSharpHarness(t *testing.T, dotnet string) string {
	t.Helper()
	src, err := filepath.Abs(filepath.Join("..", "compatibility", "csharp", "RouterInterop"))
	if err != nil {
		t.Fatalf("project path: %v", err)
	}
	dst := t.TempDir()
	for _, f := range []string{"Program.cs", "RouterInterop.csproj"} {
		data, err := os.ReadFile(filepath.Join(src, f))
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if err := os.WriteFile(filepath.Join(dst, f), data, 0o666); err != nil {
			t.Fatalf("copy %s: %v", f, err)
		}
	}
	cmd := exec.Command(dotnet, "build", filepath.Join(dst, "RouterInterop.csproj"),
		"-c", "Release", "--nologo", "-v", "q")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build RouterInterop: %v\n%s", err, out)
	}
	matches, err := filepath.Glob(filepath.Join(dst, "bin", "Release", "net*", "RouterInterop.dll"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("RouterInterop.dll not found after build (%d matches, err %v)", len(matches), err)
	}
	return matches[0]
}
