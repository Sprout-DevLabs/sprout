package main

import (
	"slices"
	"strings"
	"testing"
	"time"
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

		main + "Full.java":   "package com.acme.other;\nclass Full { com.acme.Foo foo; }\n",
		main + "Hides.java":  "package com.acme;\nimport java.io.Foo;\nclass Hides { Foo foo; }\n",
		main + "Nested.java": "package com.acme;\nclass Nested { static class Foo {} Foo foo; int x = other.Foo; }\n",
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

	wantDeps(t, g, main+"Full.java", main+"Foo.java")
	wantDeps(t, g, main+"Hides.java")
	wantDeps(t, g, main+"Nested.java")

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

// TestKotlinScopes: a name is only the package's where Kotlin would look
// there, and enum classes, extensions and expect declarations are found by
// their names.
func TestKotlinScopes(t *testing.T) {
	g := graphFor(t, map[string]string{
		"src/Theme.kt": "package a\n\nenum class Theme { LIGHT }\n",
		"src/Lib.kt":   "package a\n\nfun write() {}\nval size = 1\nfun String.shout() = this\nprivate fun hidden() {}\nannotation class Mark\n",

		"src/UsesTheme.kt": "package a\n\nclass T { val t: Theme = Theme.LIGHT }\n",
		"src/Plain.kt":     "package a\n\nclass Plain { fun go(sink: Sink) { sink.write(); hidden() } }\n",
		"src/Locals.kt":    "package a\n\nclass Locals(val size: Int) { fun write() {}\n fun go() { write(); f(size = size) } }\n",
		"src/Loud.kt":      "package a\n\nval x = \"a\".shout()\n",
		"src/Calls.kt":     "package a\n\nval x = write()\n",
		"src/Ref.kt":       "package a\n\nval x = run(::write)\n",
		"src/Other.kt":     "package a\n\nimport b.Mark\n\n@Mark class Other\n",
		"src/Factory.kt":   "package a\n\nprivate fun Theme(x: Int) = Theme.LIGHT\nval t = Theme(1)\n",
		"common/P.kt":      "package p\n\nexpect class P\n",
		"jvm/P.kt":         "package p\n\nactual class P\n",
		"js/P.kt":          "package p\n\nactual class P\n",
	})
	wantDeps(t, g, "src/UsesTheme.kt", "src/Theme.kt")
	wantDeps(t, g, "src/Plain.kt")
	wantDeps(t, g, "src/Locals.kt")
	wantDeps(t, g, "src/Loud.kt", "src/Lib.kt")
	wantDeps(t, g, "src/Calls.kt", "src/Lib.kt")
	wantDeps(t, g, "src/Ref.kt", "src/Lib.kt")
	wantDeps(t, g, "src/Other.kt")
	wantDeps(t, g, "src/Factory.kt", "src/Theme.kt")
	wantDeps(t, g, "jvm/P.kt", "common/P.kt")
	wantDeps(t, g, "common/P.kt")
}

// A file made to be slow isn't. Unbounded, "val val val" takes over 10 s at this
// size; it's small enough to stay quick under the race detector.
func TestJVMHostileFile(t *testing.T) {
	for _, word := range []string{"val ", "val a 1. ", "class ", "fun <", "a."} {
		start := time.Now()
		parseJVM("kt", "a.kt", []byte(strings.Repeat(word, 48_000/len(word))))
		if took := time.Since(start); took > 8*time.Second {
			t.Errorf("%q repeated: %v", word, took)
		}
	}
}
