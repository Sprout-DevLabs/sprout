import com.sun.source.tree.CompilationUnitTree;
import com.sun.source.tree.IdentifierTree;
import com.sun.source.tree.ImportTree;
import com.sun.source.tree.MemberSelectTree;
import com.sun.source.tree.Tree;
import com.sun.source.util.JavacTask;
import com.sun.source.util.TreePath;
import com.sun.source.util.TreePathScanner;
import com.sun.source.util.Trees;
import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.TreeSet;
import java.util.regex.Matcher;
import java.util.regex.Pattern;
import java.util.stream.Collectors;
import javax.lang.model.element.Element;
import javax.lang.model.element.ElementKind;
import javax.lang.model.element.Name;
import javax.lang.model.element.TypeElement;
import javax.tools.JavaCompiler;
import javax.tools.JavaFileObject;
import javax.tools.StandardJavaFileManager;
import javax.tools.ToolProvider;

/**
 * Ground truth for Java, from javac: every type a file names, in an import or in its code, and the
 * file javac finds it declared in. Dependencies aren't on the class path, so outside types don't
 * resolve; types in the repository do.
 *
 * <p>A type used without being named, as what a chained call returns, isn't counted, as in the
 * other languages: a link is something the file says.
 *
 * <pre>java Jvm.java repo graph.json</pre>
 *
 * <p>prints {rel: {specs, localSpecs, targets, altTargets}}. A class declared in several files, as
 * for several Java versions, means the one javac read first; the others are altTargets.
 */
public class Jvm {
  public static void main(String[] args) throws IOException {
    Path repo = Path.of(args[0]).toRealPath();
    List<Path> files = new ArrayList<>();
    Matcher file = Pattern.compile("\"rel\":\"((?:[^\"\\\\]|\\\\.)*\\.java)\"").matcher(Files.readString(Path.of(args[1])));
    while (file.find()) {
      if (!file.group(1).endsWith("module-info.java") && !file.group(1).endsWith("package-info.java")) {
        files.add(repo.resolve(file.group(1)));
      }
    }
    JavaCompiler javac = ToolProvider.getSystemJavaCompiler();
    StandardJavaFileManager fm = javac.getStandardFileManager(d -> {}, null, null);
    // Go on to resolve names however many errors the missing dependencies cause.
    List<String> options = List.of("-proc:none", "-implicit:none", "-XDshould-stop.ifError=FLOW", "-Xlint:none");
    JavacTask task = (JavacTask) javac.getTask(null, fm, d -> {}, options, null, fm.getJavaFileObjectsFromPaths(files));
    List<CompilationUnitTree> units = new ArrayList<>();
    task.parse().forEach(units::add);
    task.analyze();
    Trees trees = Trees.instance(task);

    Map<String, List<String>> declared = new HashMap<>(); // qualified name -> files
    for (CompilationUnitTree unit : units) {
      String pkg = unit.getPackageName() == null ? "" : unit.getPackageName() + ".";
      for (var decl : unit.getTypeDecls()) {
        if (decl instanceof com.sun.source.tree.ClassTree c) {
          declared.computeIfAbsent(pkg + c.getSimpleName(), k -> new ArrayList<>()).add(rel(repo, unit.getSourceFile()));
        }
      }
    }

    StringBuilder out = new StringBuilder("{");
    for (CompilationUnitTree unit : units) {
      String self = rel(repo, unit.getSourceFile());
      String src = unit.getSourceFile().getCharContent(true).toString();
      TreeSet<String> targets = new TreeSet<>();
      TreeSet<String> alt = new TreeSet<>();
      List<String> specs = new ArrayList<>();
      List<String> local = new ArrayList<>();
      new TreePathScanner<Void, Void>() {
        int hits;

        /** javac fills in the types of var and of lambda parameters; only what's in the source counts. */
        boolean written(Tree t, Name name) {
          long from = trees.getSourcePositions().getStartPosition(unit, t);
          long to = trees.getSourcePositions().getEndPosition(unit, t);
          return from >= 0 && to > from && src.substring((int) from, (int) to).endsWith(name.toString());
        }

        void see() {
          Element e = trees.getElement(getCurrentPath());
          if (!(e instanceof TypeElement)) {
            return;
          }
          while (e.getEnclosingElement() != null && e.getEnclosingElement().getKind() != ElementKind.PACKAGE) {
            e = e.getEnclosingElement();
          }
          TreePath at = trees.getPath(e);
          if (at == null) {
            return;
          }
          hits++;
          String to = rel(repo, at.getCompilationUnit().getSourceFile());
          if (!to.equals(self)) {
            targets.add(to);
          }
          for (String other : declared.getOrDefault(((TypeElement) e).getQualifiedName().toString(), List.of())) {
            if (!other.equals(self)) {
              alt.add(other);
            }
          }
        }

        @Override
        public Void visitIdentifier(IdentifierTree t, Void v) {
          if (written(t, t.getName())) {
            see();
          }
          return super.visitIdentifier(t, v);
        }

        @Override
        public Void visitMemberSelect(MemberSelectTree t, Void v) {
          if (written(t, t.getIdentifier())) {
            see();
          }
          return super.visitMemberSelect(t, v);
        }

        @Override
        public Void visitImport(ImportTree t, Void v) {
          String spec = t.getQualifiedIdentifier().toString();
          specs.add(spec);
          int before = hits;
          super.visitImport(t, v);
          if (hits > before) {
            local.add(spec);
          }
          return null;
        }
      }.scan(unit, null);
      out.append(out.length() > 1 ? "," : "").append(quote(self)).append(":{\"specs\":").append(list(specs))
          .append(",\"localSpecs\":").append(list(local)).append(",\"targets\":").append(list(targets))
          .append(",\"altTargets\":").append(list(alt)).append("}");
    }
    System.out.println(out.append("}"));
  }

  static String rel(Path repo, JavaFileObject f) {
    return repo.relativize(Path.of(f.toUri())).toString().replace('\\', '/');
  }

  static String list(Iterable<String> items) {
    List<String> quoted = new ArrayList<>();
    items.forEach(s -> quoted.add(quote(s)));
    return quoted.stream().collect(Collectors.joining(",", "[", "]"));
  }

  static String quote(String s) {
    return '"' + s.replace("\\", "\\\\").replace("\"", "\\\"") + '"';
  }
}
