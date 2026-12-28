// Ground truth for Kotlin. Kotlin's compiler can't analyze a project without
// its dependencies, so files are parsed with the tree-sitter grammar, and
// names resolved by the language's scoping rules, innermost first: local
// names and members, imports by name, the file's own package, then imports
// ending in .*.
//
//   node kt.mjs <repo> <graph.json>   (prints {rel: {specs, localSpecs, targets, altTargets}})
//
// Some names need types to resolve. Files they could mean are altTargets,
// accepted but not required:
//
// - After a dot, x.second() is a member of x or an extension in scope.
// - A function or property named on its own may belong to an implicit
//   receiver: a supertype, an extension's receiver, a lambda's.
// - When the file declares a function itself, another file's may be an
//   overload of it.
//
// Files the grammar can't parse aren't scored, and links to them are
// altTargets.

import { Language, Parser } from 'web-tree-sitter';
import fs from 'node:fs';
import path from 'node:path';
import { createRequire } from 'node:module';

const [repo, graphFile] = process.argv.slice(2).map((p) => path.resolve(p));
const files = JSON.parse(fs.readFileSync(graphFile, 'utf8')).files.filter((f) => f.lang === 'kt' || f.lang === 'java');
await Parser.init();
const parser = new Parser();
parser.setLanguage(await Language.load(createRequire(import.meta.url).resolve('@tree-sitter-grammars/tree-sitter-kotlin/tree-sitter-kotlin.wasm')));

const kids = (n, ...types) => n.namedChildren.filter((c) => types.includes(c.type));
const kid = (n, ...types) => kids(n, ...types)[0];
const text = (n) => n.text.replace(/`/g, '');
const TYPES = ['class_declaration', 'object_declaration', 'type_alias'];

// What files declare outside any class: package -> name -> [{rel, ext}],
// where ext is an extension, as in fun String.name().
const packages = new Map();
function declare(pkg, name, rel, ext = false) {
  if (!packages.has(pkg)) packages.set(pkg, new Map());
  const names = packages.get(pkg);
  if (!names.has(name)) names.set(name, []);
  names.get(name).push({ rel, ext });
}
const isReceiver = (c) => /_type$/.test(c.type);

const parsed = [];
const broken = new Set();
for (const f of files) {
  // The grammar reads an annotated "annotation class X" as an expression;
  // without the first word it's a class like any other.
  const src = fs.readFileSync(path.join(repo, f.rel), 'utf8').replace(/\bannotation(?=\s+class\b)/g, ' '.repeat(10));
  const stem = path.basename(f.rel, path.extname(f.rel));
  if (f.lang === 'java') { // its public class has the file's name
    declare(src.match(/^\s*package\s+([\w.]+)/m)?.[1] ?? '', stem, f.rel);
    continue;
  }
  const root = parser.parse(src).rootNode;
  const pkg = kid(root, 'package_header')?.namedChildren.at(-1).text.replace(/[\s`]/g, '') ?? '';
  if (root.hasError) broken.add(f.rel);
  else parsed.push({ rel: f.rel, root, pkg });
  let facade = false; // Java and .* imports see its functions as members of FileKt
  for (const d of root.namedChildren) {
    if (/\bprivate\b/.test(kid(d, 'modifiers')?.text ?? '')) continue; // to its file
    if (TYPES.includes(d.type)) declare(pkg, text(kid(d, 'identifier')), f.rel);
    if (d.type === 'function_declaration') {
      declare(pkg, text(d.childForFieldName('name')), f.rel, d.namedChildren.some(isReceiver) && isExtension(d));
      facade = true;
    }
    if (d.type === 'property_declaration') {
      for (const v of declaredBy(d)) declare(pkg, text(kid(v, 'identifier')), f.rel, d.namedChildren.some(isReceiver));
      facade = true;
    }
  }
  if (facade) declare(pkg, stem[0].toUpperCase() + stem.slice(1) + 'Kt', f.rel);
}

// A function's return type is a child too, but it comes after the name.
function isExtension(d) {
  return d.namedChildren.find(isReceiver).startIndex < d.childForFieldName('name').startIndex;
}

function declaredBy(property) {
  const many = kid(property, 'multi_variable_declaration');
  return kids(many ?? property, 'variable_declaration');
}

const find = (pkg, name) => packages.get(pkg)?.get(name) ?? [];
const rels = (found) => found.map((d) => d.rel);

// The declaration a dotted name means, by its longest package.
function qualified(parts) {
  for (let i = parts.length - 1; i > 0; i--) {
    if (packages.has(parts.slice(0, i).join('.'))) return rels(find(parts.slice(0, i).join('.'), parts[i]));
  }
  return [];
}

const out = {};
for (const { rel, root, pkg } of parsed) {
  const targets = new Set();
  const alt = new Set();
  const specs = [];
  const localSpecs = [];
  const named = new Set(); // names bound by an import
  const visible = [pkg];
  const need = (list) => list.forEach((t) => t !== rel && (broken.has(t) ? alt : targets).add(t));
  const accept = (list) => list.forEach((t) => t !== rel && alt.add(t));

  for (const h of kids(root, 'import')) {
    const parts = kid(h, 'qualified_identifier').namedChildren.map(text);
    const star = /\*\s*$/.test(h.text);
    const spec = parts.join('.') + (star ? '.*' : '');
    specs.push(spec);
    if (star && packages.has(parts.join('.'))) {
      visible.push(parts.join('.'));
      localSpecs.push(spec);
      continue;
    }
    const t = qualified(parts);
    if (t.length) localSpecs.push(spec);
    need(t);
    if (!star) named.add(text(kid(h, 'identifier') ?? kid(h, 'qualified_identifier').namedChildren.at(-1)));
  }

  // name on its own, where inner are the names scopes around it declare.
  const bare = (name, inner, implicit) => {
    if (inner.has(name) || named.has(name)) return;
    for (const p of visible) {
      const found = find(p, name);
      if (!found.length) continue;
      if (found.some((d) => d.rel === rel)) { // it, or an overload
        if (!/^[A-Z]/.test(name)) accept(rels(found));
      } else if (found.some((d) => d.ext) || (implicit && !/^[A-Z]/.test(name))) {
        accept(rels(found));
        continue; // or one from a package further out
      } else {
        need(rels(found));
      }
      return;
    }
  };

  const walk = (n, inner, implicit) => {
    if (['import', 'package_header'].includes(n.type)) return;
    if (opens(n)) {
      inner = new Set([...inner, ...declaredIn(n)]);
      implicit ||= n.type === 'lambda_literal' || Boolean(kid(n, 'delegation_specifiers'))
        || (n.type === 'function_declaration' && n.namedChildren.some(isReceiver) && isExtension(n))
        || (n.type === 'property_declaration' && n.namedChildren.some(isReceiver));
    }
    // An actual is checked against its expect.
    if (n.parent === null) for (const d of n.namedChildren) if (isActual(d)) accept(rels(find(pkg, text(d.childForFieldName('name') ?? kid(d, 'identifier') ?? declaredBy(d)[0].namedChildren[0]))));
    if (n.type === 'identifier' && !isDeclared(n)) {
      const p = n.parent;
      const name = text(n);
      const first = p.namedChildren.find((c) => c.type === 'identifier');
      if ((p.type === 'navigation_expression' && p.namedChildren[0].id !== n.id) || (p.type === 'infix_expression' && p.namedChildren[1].id === n.id)) {
        for (const v of visible) accept(rels(find(v, name).filter((d) => d.ext)));
      } else if (p.type !== 'user_type' || first.id === n.id) {
        bare(name, inner, implicit);
      }
    }
    if (n.type === 'navigation_expression' || n.type === 'user_type') {
      const parts = n.text.replace(/\s/g, '').split('.');
      if (parts.length > 1 && !inner.has(parts[0]) && parts.every((s) => /^\w+$/.test(s))) need(qualified(parts));
    }
    for (const c of n.namedChildren) walk(c, inner, implicit);
  };
  walk(root, new Set(), false);
  out[rel] = { specs, localSpecs, targets: [...targets], altTargets: [...alt] };
}
process.stdout.write(JSON.stringify(out));

function isActual(d) {
  return /\bactual\b/.test(kid(d, 'modifiers')?.text ?? '');
}

function opens(n) {
  return ['class_declaration', 'object_declaration', 'companion_object', 'object_literal', 'enum_entry', 'function_declaration', 'anonymous_function',
    'secondary_constructor', 'property_declaration', 'getter', 'setter', 'lambda_literal', 'block', 'for_statement', 'when_expression',
    'catch_block', 'type_alias'].includes(n.type);
}

// The names a scope declares for what's inside it: parameters, type
// parameters, locals and members, but not those of the scopes within it.
function declaredIn(n) {
  const names = [];
  const visit = (c) => {
    if (['parameter', 'class_parameter', 'variable_declaration', 'type_parameter', 'enum_entry', ...TYPES, 'companion_object', 'function_declaration'].includes(c.type)) {
      const id = c.childForFieldName('name') ?? kid(c, 'identifier');
      if (id) names.push(text(id));
    }
    if (c.type === 'companion_object') c.namedChildren.forEach(visit); // its members need no prefix
    if (!opens(c)) c.namedChildren.forEach(visit);
    if (c.type === 'property_declaration') declaredBy(c).forEach(visit);
  };
  if (n.type === 'catch_block') names.push(text(kid(n, 'identifier')));
  n.namedChildren.forEach(visit);
  return names;
}

// Whether an identifier is the name being declared, or a label, rather than
// a use: also a named argument, as sink in write(sink = out).
function isDeclared(n) {
  const p = n.parent;
  if (p.type === 'value_argument') return p.namedChildCount > 1 && p.namedChildren[0].id === n.id;
  if (['return_expression', 'this_expression', 'super_expression', 'labeled_expression', 'label', 'break_expression', 'continue_expression'].includes(p.type)) return p.childForFieldName('label')?.id === n.id || p.type !== 'return_expression';
  return ['parameter', 'class_parameter', 'variable_declaration', 'type_parameter', 'enum_entry', 'catch_block', 'companion_object', ...TYPES, 'function_declaration'].includes(p.type)
    && (p.childForFieldName('name') ?? kid(p, 'identifier')).id === n.id;
}
