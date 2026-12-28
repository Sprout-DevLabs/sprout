package main

import (
	"slices"
	"testing"
)

// TestJVMLinks: Java and Kotlin files link through their package, which
// needs no import, and through imports by name, static and with .*.
func TestJVMLinks(t *testing.T) {
	const main, test = "src/main/java/com/acme/", "src/test/java/com/acme/"
	g := graphFor(t, map[string]string{
		"pom.xml":              "<project/>",
		main + "Foo.java":      "package com.acme;\npublic class Foo { public static int f() { return 1; } }\n",
		main + "Bar.java":      "package com.acme;\nclass Bar { char q = '\"'; Foo foo; }\n",
		main + "Quiet.java":    "package com.acme;\n// Foo\n/* Foo */\nclass Quiet { String s = \"Foo \\\" Foo\"; String t = \"\"\"\n Foo \"\"\"; }\n",
		main + "web/Api.java":  "package com.acme.web;\nimport com.acme.*;\nclass Api { Foo foo; }\n",
		main + "web/Stat.java": "package com.acme.web;\nimport static com.acme.Foo.f;\nclass Stat { int x = f(); }\n",
		main + "web/Same.java": "package com.acme.web;\nclass Foo {}\n", // another package's Foo
		main + "web/None.java": "package com.acme.web;\nclass None { Foo foo; }\n",
		test + "FooTest.java":  "package com.acme;\nclass FooTest { void t() { Foo.f(); } }\n",

		"app/src/main/kotlin/Util.kt":        "package com.acme.util\n\nfun helper(x: Int) = x\n\nfun <T> List<T>.second(): T = this[1]\n\nclass Box(val size: Int) { fun inner() {} }\n",
		"app/src/main/kotlin/Main.kt":        "package com.acme.app\n\nimport com.acme.util.helper as h\n\nfun main() { h(1) }\n",
		"app/src/main/kotlin/Star.kt":        "package com.acme.app\n\nimport com.acme.util.*\n\nval s = listOf(1, 2).second()\n",
		"app/src/main/kotlin/Idle.kt":        "package com.acme.app\n\nimport com.acme.util.*\n\nval size = 1\n\nfun inner() {}\n",
		"app/src/main/java/Calls.java":       "package com.acme.app;\nimport com.acme.util.UtilKt;\nclass Calls { int x = UtilKt.helper(1); }\n",
		"app/src/androidTest/kotlin/Boxy.kt": "package com.acme.util\n\nval b = Box(1)\n",
	})
	wantDeps(t, g, main+"Bar.java", main+"Foo.java")
	wantDeps(t, g, main+"Quiet.java")
	wantDeps(t, g, main+"web/Stat.java", main+"Foo.java")
	wantDeps(t, g, main+"web/None.java", main+"web/Same.java")
	wantDeps(t, g, test+"FooTest.java", main+"Foo.java")
	const kt = "app/src/main/kotlin/"
	wantDeps(t, g, kt+"Main.kt", kt+"Util.kt")
	wantDeps(t, g, kt+"Star.kt", kt+"Util.kt")
	wantDeps(t, g, kt+"Idle.kt")
	wantDeps(t, g, "app/src/main/java/Calls.java", kt+"Util.kt")
	wantDeps(t, g, "app/src/androidTest/kotlin/Boxy.kt", kt+"Util.kt")

	for rel, want := range map[string]bool{test + "FooTest.java": true, "app/src/androidTest/kotlin/Boxy.kt": true, main + "Bar.java": false} {
		if id, _ := g.ID(rel); g.Files[id].Test != want {
			t.Errorf("%s: test is %v, want %v", rel, !want, want)
		}
	}
	for from, want := range map[string]string{main + "Bar.java": "uses Foo", main + "web/Stat.java": "imports com.acme.Foo.f", test + "FooTest.java": "uses Foo"} {
		f, _ := g.ID(from)
		to, _ := g.ID(main + "Foo.java")
		if why := g.Why(f, to); why != want {
			t.Errorf("%s: %q, want %q", from, why, want)
		}
	}
	// Both Foos match: the wildcard's and, as Java prefers, its own package's.
	id, _ := g.ID(main + "web/Api.java")
	foo, _ := g.ID(main + "Foo.java")
	if !slices.Contains(g.Deps(id), foo) {
		t.Error("import com.acme.* doesn't link Api.java to Foo.java")
	}
}
