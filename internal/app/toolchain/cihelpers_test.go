// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package toolchain_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/app/toolchain"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// TestCacheDiscriminator_IsStableAndVariesWithEveryInput covers the cache-key discriminator, which had no
// test. It decides whether two setup-toolchain runs share a cache, so a
// collision serves one run's tool set to another.
func TestCacheDiscriminator_IsStableAndVariesWithEveryInput(t *testing.T) {
	t.Parallel()

	base := toolchain.CacheDiscriminatorInput{Tools: "go,node", InstallDevTools: "true", ExtraCachePaths: "~/.cargo"}

	got := toolchain.CacheDiscriminator(base)
	if len(got) != 16 {
		t.Errorf("discriminator = %q, want 16 characters", got)
	}

	// Stable across calls: the key has to be the same on the restore run
	// as it was on the save run.
	if again := toolchain.CacheDiscriminator(base); again != got {
		t.Errorf("not stable: %q then %q", got, again)
	}

	// Every input participates. If one did not, two runs differing only
	// in that field would share a cache.
	for _, tc := range []struct {
		name   string
		mutate func(*toolchain.CacheDiscriminatorInput)
	}{
		{name: "tools", mutate: func(in *toolchain.CacheDiscriminatorInput) { in.Tools = "go" }},
		{name: "dev tools", mutate: func(in *toolchain.CacheDiscriminatorInput) { in.InstallDevTools = "false" }},
		{name: "extra paths", mutate: func(in *toolchain.CacheDiscriminatorInput) { in.ExtraCachePaths = "~/.m2" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			in := base
			tc.mutate(&in)

			if toolchain.CacheDiscriminator(in) == got {
				t.Errorf("changing %s did not change the discriminator", tc.name)
			}
		})
	}
}

// TestSetupMiseEnv_IsolatesMutableTreesWhenCacheIsOff covers the reason
// the cache flag exists. With caching off, mise's data, cache and state
// trees are redirected under the runner temp directory so a run does not
// read or write the shared trees under $HOME.
//
// The test sets HOME itself, because the code under test creates
// ~/.local/share/mise and would otherwise touch the developer's own.
func TestSetupMiseEnv_IsolatesMutableTreesWhenCacheIsOff(t *testing.T) {
	// No t.Parallel(): mutates HOME via t.Setenv.
	home := canonicalSetupTempDir(t)
	t.Setenv("HOME", home)

	runnerTemp := canonicalSetupTempDir(t)
	dir := canonicalSetupTempDir(t)
	pathFile := filepath.Join(dir, "path")
	envFile := filepath.Join(dir, "env")

	if err := toolchain.SetupMiseEnv(toolchain.SetupMiseEnvInput{
		Cache:      "false",
		BinHome:    filepath.Join(dir, "bin"),
		PathFile:   pathFile,
		EnvFile:    envFile,
		RunnerTemp: runnerTemp,
	}); err != nil {
		t.Fatal(err)
	}

	env := string(readFileOrFail(t, envFile))

	// All three mutable trees point inside the runner temp dir.
	for _, key := range []string{"MISE_DATA_DIR", "MISE_CACHE_DIR", "MISE_STATE_DIR"} {
		value := envFileValue(t, env, key)
		if value == "" {
			t.Errorf("%s not written to the env file:\n%s", key, env)

			continue
		}

		if !strings.HasPrefix(value, runnerTemp) {
			t.Errorf("%s = %q, want it under the runner temp dir %q", key, value, runnerTemp)
		}

		if _, err := os.Stat(value); err != nil {
			t.Errorf("%s directory was not created: %v", key, err)
		}
	}

	// The config dir is isolated in both modes.
	if cfg := envFileValue(t, env, "MISE_CONFIG_DIR"); !strings.HasPrefix(cfg, runnerTemp) {
		t.Errorf("MISE_CONFIG_DIR = %q, want it under the runner temp dir", cfg)
	}
}

// TestSetupMiseEnv_CachedModeLeavesTheSharedTreesAlone is the other side:
// with caching on, the mutable trees are deliberately NOT redirected, so
// the runner's cache is what mise reads and writes.
func TestSetupMiseEnv_CachedModeLeavesTheSharedTreesAlone(t *testing.T) {
	// No t.Parallel(): mutates HOME via t.Setenv.
	t.Setenv("HOME", canonicalSetupTempDir(t))

	dir := canonicalSetupTempDir(t)
	envFile := filepath.Join(dir, "env")

	if err := toolchain.SetupMiseEnv(toolchain.SetupMiseEnvInput{
		Cache:      "true",
		BinHome:    filepath.Join(dir, "bin"),
		PathFile:   filepath.Join(dir, "path"),
		EnvFile:    envFile,
		RunnerTemp: canonicalSetupTempDir(t),
	}); err != nil {
		t.Fatal(err)
	}

	env := string(readFileOrFail(t, envFile))
	for _, key := range []string{"MISE_DATA_DIR", "MISE_CACHE_DIR", "MISE_STATE_DIR"} {
		if strings.Contains(env, key) {
			t.Errorf("%s was redirected despite caching being enabled:\n%s", key, env)
		}
	}
}

func TestSetupMiseEnv_Refusals(t *testing.T) {
	// No t.Parallel(): mutates HOME via t.Setenv.
	t.Setenv("HOME", canonicalSetupTempDir(t))

	dir := canonicalSetupTempDir(t)
	valid := toolchain.SetupMiseEnvInput{
		Cache: "true", BinHome: filepath.Join(dir, "bin"),
		PathFile: filepath.Join(dir, "path"), EnvFile: filepath.Join(dir, "env"),
		RunnerTemp: dir,
	}

	for _, tc := range []struct {
		name   string
		mutate func(*toolchain.SetupMiseEnvInput)
	}{
		// Neither "" nor a recognised value: anything else is refused
		// rather than guessed, because guessing wrong either leaks a
		// shared cache into an isolated run or discards a wanted one.
		{name: "unknown cache value", mutate: func(in *toolchain.SetupMiseEnvInput) { in.Cache = "False" }},
		{name: "numeric cache value", mutate: func(in *toolchain.SetupMiseEnvInput) { in.Cache = "0" }},
		{name: "no path file", mutate: func(in *toolchain.SetupMiseEnvInput) { in.PathFile = "" }},
		{name: "no env file", mutate: func(in *toolchain.SetupMiseEnvInput) { in.EnvFile = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := valid
			tc.mutate(&in)

			if err := toolchain.SetupMiseEnv(in); !errors.Is(err, errs.ErrUsage) {
				t.Errorf("err = %v, want ErrUsage", err)
			}
		})
	}
}

// A job without a home of its own, as on a pool that runs jobs as an
// arbitrary UID with no passwd entry, is refused before mise is set up in
// the filesystem root, and told how to give the job one.
func TestSetupMiseEnv_RefusesAJobWithoutAWritableHome(t *testing.T) {
	// No t.Parallel(): mutates HOME via t.Setenv.
	if os.Geteuid() == 0 {
		t.Skip("root may have / as its home")
	}

	t.Setenv("HOME", "/")

	dir := canonicalSetupTempDir(t)

	err := toolchain.SetupMiseEnv(toolchain.SetupMiseEnvInput{
		Cache: "true", BinHome: filepath.Join(dir, "bin"),
		PathFile: filepath.Join(dir, "path"), EnvFile: filepath.Join(dir, "env"),
		RunnerTemp: dir,
	})
	if !errors.Is(err, errs.ErrPrerequisite) || !strings.Contains(err.Error(), "HOME is /") || !strings.Contains(err.Error(), "ENV HOME=") {
		t.Fatalf("err = %v, want the HOME refusal", err)
	}

	if _, statErr := os.Stat(filepath.Join(dir, "path")); !os.IsNotExist(statErr) {
		t.Errorf("the path file was written before the refusal (stat err = %v)", statErr)
	}
}

func canonicalSetupTempDir(t *testing.T) string {
	t.Helper()

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	return root
}

func readFileOrFail(t *testing.T, path string) []byte {
	t.Helper()

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return body
}

// envFileValue returns the value of key from a runner env *file* body.
// The existing envValue helper takes an already-split []string.
func envFileValue(t *testing.T, body, key string) string {
	t.Helper()

	for line := range strings.SplitSeq(body, "\n") {
		if after, ok := strings.CutPrefix(line, key+"="); ok {
			return after
		}
	}

	return ""
}

// A job downloads Go once: mise brings it when the consumer's mise config
// declares go, in either config file, and go.mod decides otherwise. Only for
// mise's Go does the command write what setup-go would have.
func TestSetup_GoEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	for name, test := range map[string]struct{ file, config, gopath, provider, path, env string }{
		"declared in .mise.toml": {".mise.toml", "[tools]\ngo = \"1.26.6\"\n", "", toolchain.GoProviderMise, filepath.Join(home, "go", "bin") + "\n", "GOTOOLCHAIN=local\n"},
		"declared in mise.toml":  {"mise.toml", "[tools]\ngo = \"1.26.6\"\n", "/gopath/a" + string(os.PathListSeparator) + "/gopath/b", toolchain.GoProviderMise, "/gopath/a/bin\n", "GOTOOLCHAIN=local\n"},
		"only a go: tool":        {".mise.toml", "[tools]\n\"go:example.com/tool\" = \"1.0.0\"\n", "", toolchain.GoProviderGoMod, "", ""},
		"no mise config":         {"", "", "", toolchain.GoProviderGoMod, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GOPATH", test.gopath)

			root := t.TempDir()
			if test.file != "" {
				writeToolchainFile(t, root, test.file, test.config)
			}

			in := toolchain.SetupGoEnvInput{Root: root, PathFile: filepath.Join(t.TempDir(), "path"), EnvFile: filepath.Join(t.TempDir(), "env")}

			provider, _, err := toolchain.SetupGoEnv(t.Context(), in)
			if err != nil || provider != test.provider {
				t.Fatalf("SetupGoEnv = %q, %v; want %q", provider, err, test.provider)
			}

			path, _ := os.ReadFile(in.PathFile)
			env, _ := os.ReadFile(in.EnvFile)

			if string(path) != test.path || string(env) != test.env {
				t.Fatalf("path file %q, env file %q; want %q and %q", path, env, test.path, test.env)
			}
		})
	}
}

// Without Go in the mise config, the job image's Go is used when it is the
// release go.mod names, so setup-go, which needs Node, does not run in a Go
// runtime image. Any other Go is setup-go's to replace, and so is a go that
// cannot report its release, such as a mise shim with no version set, with a
// notice.
func TestSetupGoEnv_UsesTheImagesGoWhenGoModNamesIt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GOPATH", "")
	t.Setenv("GOTOOLCHAIN", "auto")

	for name, test := range map[string]struct{ gomod, local, provider string }{
		"same release":                  {"module m\n\ngo 1.27.4\n", "go1.27.4", toolchain.GoProviderImage},
		"a later patch":                 {"module m\n\ngo 1.27.0\n", "go1.27.4", toolchain.GoProviderImage},
		"the toolchain line":            {"module m\n\ngo 1.27.0\n\ntoolchain go1.27.6\n", "go1.27.4", toolchain.GoProviderGoMod},
		"a met toolchain line":          {"module m\n\ngo 1.27.0\n\ntoolchain go1.27.2\n", "go1.27.4", toolchain.GoProviderImage},
		"a go line above the toolchain": {"module m\n\ngo 1.27.6\n\ntoolchain go1.27.2\n", "go1.27.4", toolchain.GoProviderGoMod},
		"another language":              {"module m\n\ngo 1.27.0\n", "go1.28.1", toolchain.GoProviderGoMod},
		"an older patch":                {"module m\n\ngo 1.27.5\n", "go1.27.4", toolchain.GoProviderGoMod},
		"no go on PATH":                 {"module m\n\ngo 1.27.4\n", "", toolchain.GoProviderGoMod},
		"a go.mod without a go":         {"module m\n", "go1.27.4", toolchain.GoProviderGoMod},
		"a go that cannot report it":    {"module m\n\ngo 1.27.4\n", "fails", toolchain.GoProviderGoMod},
	} {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()

			if test.local != "" {
				// Under toolchain selection the go command would switch to
				// another release and report that.
				script := "#!/bin/sh\nif [ \"$GOTOOLCHAIN\" = local ]; then echo " + test.local + "; else echo go1.99.0; fi\n"
				if test.local == "fails" {
					script = "#!/bin/sh\necho 'mise ERROR No version is set for shim: go' >&2\nexit 1\n"
				}

				writeToolchainFile(t, bin, "go", script)

				if err := os.Chmod(filepath.Join(bin, "go"), 0o700); err != nil {
					t.Fatal(err)
				}
			}

			t.Setenv("PATH", bin)

			root := t.TempDir()
			writeToolchainFile(t, root, "go.mod", test.gomod)

			in := toolchain.SetupGoEnvInput{Root: root, PathFile: filepath.Join(t.TempDir(), "path"), EnvFile: filepath.Join(t.TempDir(), "env")}

			provider, notice, err := toolchain.SetupGoEnv(t.Context(), in)
			if err != nil || provider != test.provider {
				t.Fatalf("SetupGoEnv = %q, %v; want %q", provider, err, test.provider)
			}

			if (notice != "") != (test.local == "fails") {
				t.Fatalf("notice %q, want one only for a go that fails", notice)
			}

			// The image's Go gets what setup-go would have written.
			wantPath, wantEnv := "", ""
			if provider == toolchain.GoProviderImage {
				wantPath, wantEnv = filepath.Join(home, "go", "bin")+"\n", "GOTOOLCHAIN=local\n"
			}

			path, _ := os.ReadFile(in.PathFile)
			env, _ := os.ReadFile(in.EnvFile)

			if string(path) != wantPath || string(env) != wantEnv {
				t.Fatalf("path file %q, env file %q; want %q and %q", path, env, wantPath, wantEnv)
			}
		})
	}
}

func TestSetupGoEnv_ToolSubset(t *testing.T) {
	for _, scenario := range []struct {
		name, tools string
		refused     bool
	}{
		{"all tools", "", false},
		{"explicit runtime", "go aqua:example/packager", false},
		{"backend runtime", "go:example.com/tool", false},
		{"missing runtime", "aqua:example/packager", true},
		{"unknown tool", "go missing", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("GOPATH", "")
			root, files := t.TempDir(), t.TempDir()
			writeToolchainFile(t, root, ".mise.toml", "[tools]\ngo='1.27.3'\n'aqua:example/packager'='1.0.0'\n'go:example.com/tool'='1.0.0'\n")

			provider, _, err := toolchain.SetupGoEnv(t.Context(), toolchain.SetupGoEnvInput{
				Root: root, PathFile: filepath.Join(files, "path"), EnvFile: filepath.Join(files, "env"), Tools: scenario.tools,
			})
			if scenario.refused {
				if !errors.Is(err, errs.ErrUsage) {
					t.Fatalf("provider=%q err=%v, want refusal", provider, err)
				}

				entries, readErr := os.ReadDir(files)
				if readErr != nil || len(entries) != 0 {
					t.Fatalf("refusal changed runner files: %v, %v", entries, readErr)
				}
			} else if err != nil || provider != toolchain.GoProviderMise {
				t.Fatalf("provider=%q err=%v, want mise", provider, err)
			}
		})
	}
}

func TestSetupGoEnv_Refusals(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	files := t.TempDir()
	in := toolchain.SetupGoEnvInput{Root: root, PathFile: filepath.Join(files, "path"), EnvFile: filepath.Join(files, "env")}

	for _, missing := range []toolchain.SetupGoEnvInput{{Root: root, EnvFile: in.EnvFile}, {Root: root, PathFile: in.PathFile}} {
		if _, _, err := toolchain.SetupGoEnv(t.Context(), missing); !errors.Is(err, errs.ErrUsage) {
			t.Errorf("%+v: %v, want a usage error", missing, err)
		}
	}

	writeToolchainFile(t, root, ".mise.toml", "[tools\n")

	if _, _, err := toolchain.SetupGoEnv(t.Context(), in); !errors.Is(err, errs.ErrMalformedInput) {
		t.Errorf("a malformed config: %v", err)
	}

	if entries, err := os.ReadDir(files); err != nil || len(entries) != 0 {
		t.Errorf("a refusal wrote %v (%v)", entries, err)
	}
}

// A tool cache the job can write is the runner's to keep: nothing is written.
func TestToolCacheEnv_KeepsAWritableCache(t *testing.T) {
	t.Parallel()

	dir := canonicalSetupTempDir(t)
	envFile := filepath.Join(dir, "env")

	notice, err := toolchain.ToolCacheEnv(toolchain.ToolCacheEnvInput{ToolCache: filepath.Join(dir, "cache"), RunnerTemp: dir, EnvFile: envFile})
	if err != nil || notice != "" {
		t.Fatalf("notice %q, err %v; want neither", notice, err)
	}

	if _, statErr := os.Stat(envFile); !os.IsNotExist(statErr) {
		t.Errorf("the env file was written (stat err = %v)", statErr)
	}
}

// A root job whose cache it cannot write moves it too, and the notice names
// that cause alone: no other user is involved.
func TestToolCacheEnv_RootNamesNoOtherUser(t *testing.T) {
	t.Parallel()

	dir := canonicalSetupTempDir(t)

	// A cache under a file is unwritable for root too.
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	notice, err := toolchain.ToolCacheEnv(toolchain.ToolCacheEnvInput{ToolCache: filepath.Join(file, "hostedtoolcache"), RunnerTemp: dir, EnvFile: filepath.Join(dir, "env")})
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(notice, "is not writable by this job (UID 0)") || strings.Contains(notice, "another user") || strings.Contains(notice, "non-root") {
		t.Errorf("a root job's notice:\n%s", notice)
	}
}

// An unset or root-owned cache moves under the job's temp directory, and
// the notice says why and how the runner keeps tools between jobs.
func TestToolCacheEnv_MovesAnUnwritableCacheUnderTheJobTemp(t *testing.T) {
	t.Parallel()

	readOnly := filepath.Join(canonicalSetupTempDir(t), "opt")
	if err := os.Mkdir(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}

	cases := map[string]string{"unset": ""}
	if os.Geteuid() != 0 {
		cases["root's"] = filepath.Join(readOnly, "hostedtoolcache")
	}

	for name, cache := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := canonicalSetupTempDir(t)
			envFile := filepath.Join(dir, "env")

			notice, err := toolchain.ToolCacheEnv(toolchain.ToolCacheEnvInput{ToolCache: cache, RunnerTemp: dir, EnvFile: envFile, EffectiveUID: 1000680000})
			if err != nil {
				t.Fatal(err)
			}

			fallback := filepath.Join(dir, "hostedtoolcache")
			if got := envFileValue(t, string(readFileOrFail(t, envFile)), "RUNNER_TOOL_CACHE"); got != fallback {
				t.Errorf("RUNNER_TOOL_CACHE = %q, want %q", got, fallback)
			}

			if info, statErr := os.Stat(fallback); statErr != nil || !info.IsDir() {
				t.Errorf("the fallback cache was not created: %v", statErr)
			}

			for _, want := range []string{"RUNNER_TOOL_CACHE", fallback, "/opt/hostedtoolcache, belongs to root", "non-root", "set RUNNER_TOOL_CACHE in the runner's environment"} {
				if !strings.Contains(notice, want) {
					t.Errorf("the notice lacks %q:\n%s", want, notice)
				}
			}
		})
	}
}

func TestToolCacheEnv_Refusals(t *testing.T) {
	t.Parallel()

	dir := canonicalSetupTempDir(t)
	for _, in := range []toolchain.ToolCacheEnvInput{{RunnerTemp: dir}, {EnvFile: filepath.Join(dir, "env")}} {
		if _, err := toolchain.ToolCacheEnv(in); !errors.Is(err, errs.ErrUsage) {
			t.Errorf("%+v: err = %v, want ErrUsage", in, err)
		}
	}
}
