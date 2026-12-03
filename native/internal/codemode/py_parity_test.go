package codemode

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLanguageMatchesPythonWorker(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed")
	}
	snippets := []string{
		"return [i*i for i in range(5) if i % 2 == 0]",
		"return {k: k*k for k in range(3)}",
		"return sorted({i for i in range(4) if i})",
		"xs = []\nfor i in range(3):\n    xs.append(i)\nreturn xs",
		"total = 0\nfor a, b in zip([1, 2], [10, 20]):\n    total += a + b\nreturn total",
		"try:\n    x = 1 / 0\nexcept ZeroDivisionError:\n    x = 'z'\nreturn x",
		"try:\n    x = int('nope')\nexcept ValueError as err:\n    x = str(err)\nelse:\n    x = 'ok'\nreturn x",
		"hit = ''\ntry:\n    hit += 't'\nfinally:\n    hit += 'f'\nreturn hit",
		"return f'n={1 + 2}'",
		"return f'{\"ab\"!r}'",
		"return f'{{ok}} {2 * 3}'",
		"return sum(i for i in range(4))",
		"return sorted([3, 1, 2], reverse=True)",
		"return sorted(['bb', 'a', 'ccc'], key=lambda s: len(s))",
		"return list(enumerate(['a', 'b']))",
		"return [a + b for a, b in zip('ab', 'cd')]",
		"return list(map(lambda n: n * 2, range(3)))",
		"return list(filter(None, [0, 1, '', 'x']))",
		"return [abs(n) for n in (-2, 3)]",
		"return (min(3, 1, 2), max([4, 9, 1]))",
		"return (divmod(7, 3), pow(2, 5), round(1.25, 1))",
		"return (round(5), round(5, 2), round(125, -1))",
		"await sleep(0)\nreturn 1",
		"return (chr(65), ord('B'), isinstance(True, int))",
		"return 'abcdef'[1:4] + '|' + 'abcdef'[::-1]",
		"return {'a': 1, 'b': 2}.get('c', 0)",
		"found = re.search(r'(\\d+)', 'id 42')\nreturn found.group(1)",
		"return re.sub(r'a+', 'b', 'caaad')",
		"return re.escape('a.b')",
		"def double(n):\n    return n * 2\nreturn [double(i) for i in range(3)]",
		"async def add(n):\n    return n + 1\nreturn await add(4)",
		"return json.loads(json.dumps({'ok': True, 'n': [1, 2]}))",
		"words = 'a b'.split()\nreturn ' '.join(words).upper()",
		"xs = [1, 2, 3]\nxs[0] = 9\nreturn xs",
		"n = 0\nwhile n < 3:\n    n += 1\nreturn n",
		"seen = []\nfor i in range(4):\n    if i == 2:\n        break\n    seen.append(i)\nreturn seen",
		"return (1 < 2 < 3, not 0, None is None, 'a' in 'cat')",
		"return [(x, y) for x in range(2) for y in range(2)]",
		"return (lambda x: x + 1)(4)",
		"n = 0\nfor i in range(3):\n    if i == 1:\n        continue\n    n += i\nreturn n",
	}
	for _, code := range snippets {
		want, pyErr := pythonRepr(code)
		got, err := execRepr(code)
		if pyErr != "" {
			if err == nil {
				t.Fatalf("python failed (%s) but Go returned %s for %q", pyErr, got, code)
			}
			continue
		}
		if err != nil {
			t.Fatalf("Go failed for %q: %v\npython repr %s", code, err, want)
		}
		if got != want {
			t.Fatalf("snippet mismatch\ncode:\n%s\npython: %s\ngo:     %s", code, want, got)
		}
	}
}

func execRepr(code string) (string, error) {
	if err := Validate(code); err != nil {
		return "", err
	}
	body, err := parse(code)
	if err != nil {
		return "", err
	}
	result, err := evalProgram(body, host{})
	if err != nil {
		return "", err
	}
	if result == nil {
		return "None", nil
	}
	return result.Repr(), nil
}

func pythonRepr(code string) (string, string) {
	script := `
import asyncio, json, textwrap, sys
sys.path.insert(0, "src")
from gemini_hands._code_worker import SAFE_BUILTINS, SAFE_JSON, SAFE_RE
code = sys.stdin.read()
ns = {"__builtins__": dict(SAFE_BUILTINS), "json": SAFE_JSON, "re": SAFE_RE, "print": lambda *a, **k: None}
async def sleep(n=0):
    return None
ns["sleep"] = sleep
src = "async def __user():\n" + textwrap.indent(code, "    ")
try:
    exec(src, ns, ns)
    result = asyncio.run(ns["__user"]())
except Exception as exc:
    sys.stdout.write("ERR:" + (str(exc) or type(exc).__name__))
else:
    sys.stdout.write(repr(result))
`
	cmd := exec.Command("python3", "-c", script)
	wd, err := os.Getwd()
	if err != nil {
		return "", err.Error()
	}
	cmd.Dir = filepath.Clean(filepath.Join(wd, "..", "..", ".."))
	cmd.Stdin = strings.NewReader(code)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil && !strings.HasPrefix(text, "ERR:") {
		return "", text + " " + err.Error()
	}
	if strings.HasPrefix(text, "ERR:") {
		return "", strings.TrimPrefix(text, "ERR:")
	}
	return text, ""
}
