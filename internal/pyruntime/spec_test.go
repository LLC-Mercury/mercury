package pyruntime

import "testing"

func TestParseSpecAccepts(t *testing.T) {
	ok := map[string][2]string{
		"pandas":                    {"pandas", "pandas"},
		"  NumPy ":                  {"numpy", "NumPy"},
		"numpy>=1.26,<3":            {"numpy", "numpy>=1.26,<3"},
		"numpy >= 1.26 , < 3":       {"numpy", "numpy>=1.26,<3"},
		"requests[socks]==2.32.3":   {"requests", "requests[socks]==2.32.3"},
		"requests[socks, security]": {"requests", "requests[socks,security]"},
		"Pillow~=10.0":              {"pillow", "Pillow~=10.0"},
		"scikit_learn":              {"scikit-learn", "scikit_learn"},
		"ruamel.yaml==0.18.*":       {"ruamel-yaml", "ruamel.yaml==0.18.*"},
		"foo===1.0+local.1":         {"foo", "foo===1.0+local.1"},
		"foo!=1.0":                  {"foo", "foo!=1.0"},
		"a":                         {"a", "a"},
		"openpyxl==3.1.0rc1":        {"openpyxl", "openpyxl==3.1.0rc1"},
		"package==1!2.0":            {"package", "package==1!2.0"},
	}
	for in, want := range ok {
		name, spec, err := ParseSpec(in)
		if err != nil || name != want[0] || spec != want[1] {
			t.Errorf("%q -> %q %q %v, want %v", in, name, spec, err, want)
		}
	}
}

func TestParseSpecRefuses(t *testing.T) {
	bad := []string{
		"", "   ", "-r requirements.txt", "--index-url=http://evil", "-e .", "--pre",
		"https://example.com/pkg.whl", "http://x/y", "git+https://github.com/a/b",
		"pkg @ https://example.com/pkg.whl", "pkg@file:///x", "./local", "../local", "/abs/path", `C:\pkgs\x.whl`,
		"pkg.whl/", "pkg; python_version < '3.9'", "pkg;os_name=='nt'",
		"pkg==", "pkg>=", "pkg ==1.0 extra", "pkg>>1", "pkg=1", "pkg<1.0 --hash=sha256:abc",
		"pkg[", "pkg[a b]", "pkg[a,]", "_pkg", "pkg_", ".pkg", "pk g", "pkg\n--index-url x", "pkg\x00", "пакет",
		"pkg==1.0,", "pkg==1.0,,<2", "pkg==-1", "pkg==1.0|rm", "pkg$(id)", "pkg&&ls",
		string(make([]byte, 300)), "a" + string(make([]byte, 0)) + "==" + repeat("1", 300),
	}
	for _, in := range bad {
		if name, spec, err := ParseSpec(in); err == nil {
			t.Errorf("%q accepted as %q %q", in, name, spec)
		}
	}
}

func repeat(s string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += s
	}
	return out
}

func TestNormalizeName(t *testing.T) {
	for in, want := range map[string]string{"Foo_Bar": "foo-bar", "a.b-c_d": "a-b-c-d", "A--B": "a-b"} {
		if got := normalizeName(in); got != want {
			t.Errorf("%q -> %q", in, got)
		}
	}
}
