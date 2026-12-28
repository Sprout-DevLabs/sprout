// Ground truth for TypeScript and JavaScript, from the TypeScript compiler:
// preProcessFile lists a file's imports (static, dynamic, require, export
// from), and resolveModuleName maps each one to a file using the nearest
// tsconfig.json or jsconfig.json, so "paths" aliases resolve as they do in
// the editor. The scripts in Vue, Svelte, Astro and MDX files are found by
// each one's own compiler.
//
//   node ts.mjs <repo> <graph.json> [paths]   (prints {rel: {specs, localSpecs, targets}})
//
// paths is JSON in tsconfig's "paths" form, for aliases a repository leaves
// to its framework or bundler, as SvelteKit's $lib.
//
// Workspace packages are linked into node_modules first, as npm, pnpm and
// yarn would, so "@acme/ui" resolves to the package in the repository.

import { parse as parseAstro } from '@astrojs/compiler';
import { createProcessor } from '@mdx-js/mdx';
import { parse as parseVue } from '@vue/compiler-sfc';
import { parse as parseSvelte } from 'svelte/compiler';
import ts from 'typescript';
import fs from 'node:fs';
import path from 'node:path';

const [repo, graphFile] = process.argv.slice(2, 4).map((p) => path.resolve(p));
const aliases = JSON.parse(process.argv[4] ?? '{}');
const files = JSON.parse(fs.readFileSync(graphFile, 'utf8')).files.filter((f) => f.lang === 'js');
const inScope = new Set(JSON.parse(fs.readFileSync(graphFile, 'utf8')).files.map((f) => f.rel));
const rel = (p) => path.relative(repo, p).split(path.sep).join('/');

linkWorkspaces();

const configs = new Map(); // directory -> compiler options
function optionsFor(dir) {
  if (configs.has(dir)) return configs.get(dir);
  let opts;
  const found = ['tsconfig.json', 'jsconfig.json'].map((n) => path.join(dir, n)).find((p) => fs.existsSync(p));
  if (found) {
    const { config } = ts.readConfigFile(found, ts.sys.readFile);
    opts = ts.parseJsonConfigFileContent(config ?? {}, ts.sys, dir, undefined, found).options;
  } else if (dir === repo || dir === path.dirname(dir)) {
    opts = {};
  } else {
    opts = optionsFor(path.dirname(dir));
  }
  configs.set(dir, opts);
  return opts;
}

function resolveOptions(dir) {
  const o = { ...optionsFor(dir), allowJs: true, allowImportingTsExtensions: true, noEmit: true };
  // Without an explicit strategy, resolve like a modern bundler.
  if (o.moduleResolution === undefined) {
    o.moduleResolution = ts.ModuleResolutionKind.Bundler;
    o.module = ts.ModuleKind.ESNext;
  }
  if (!o.paths && Object.keys(aliases).length) Object.assign(o, { paths: aliases, pathsBasePath: repo });
  return o;
}

const imports = (code) => ts.preProcessFile(code, true, true).importedFiles.map((i) => i.fileName);

async function specsOf(rel, src) {
  switch (path.extname(rel)) {
    case '.vue': {
      const { script, scriptSetup } = parseVue(src).descriptor;
      return [script, scriptSetup].filter(Boolean).flatMap((s) => (s.src ? [s.src] : imports(s.content)));
    }
    case '.svelte': {
      const { module, instance } = parseSvelte(src, { modern: true });
      return [module, instance].filter(Boolean).flatMap((s) => imports(src.slice(s.content.start, s.content.end)));
    }
    case '.mdx': // frontmatter isn't MDX's own syntax
      return createProcessor({ format: 'mdx' }).parse(src.replace(/^---\n[^]*?\n---\n/, '')).children
        .filter((n) => n.type === 'mdxjsEsm').flatMap((n) => imports(n.value));
    case '.astro': {
      const found = [];
      const walk = (n) => {
        if (n.type === 'frontmatter') found.push(...imports(n.value));
        if (n.type === 'element' && n.name === 'script') {
          found.push(...n.attributes.filter((a) => a.name === 'src' && a.kind === 'quoted').map((a) => a.value));
          found.push(...imports(n.children.map((c) => c.value ?? '').join('')));
        }
        n.children?.forEach(walk);
      };
      walk((await parseAstro(src)).ast);
      return found;
    }
  }
  return imports(src);
}

// The compiler only looks for its own extensions. Told that Card.vue.ts
// exists wherever Card.vue does, it finds components through the same
// aliases and package exports.
const component = /\.(vue|svelte|astro|mdx)\.ts$/;
const host = { ...ts.sys, fileExists: (p) => ts.sys.fileExists(component.test(p) ? p.slice(0, -3) : p) };

const out = {};
for (const f of files) {
  const abs = path.join(repo, f.rel);
  const src = fs.readFileSync(abs, 'utf8');
  let specs;
  try {
    specs = await specsOf(f.rel, src);
  } catch {
    continue; // its own compiler can't read it
  }
  const opts = resolveOptions(path.dirname(abs));
  const targets = new Set();
  const localSpecs = [];
  for (const spec of specs) {
    const r = ts.resolveModuleName(spec, abs, opts, host).resolvedModule;
    if (!r) continue;
    const t = rel(fs.realpathSync(r.resolvedFileName.replace(component, '.$1')));
    if (t.startsWith('..') || t.split('/').includes('node_modules') || !inScope.has(t)) continue;
    localSpecs.push(spec);
    if (t !== f.rel) targets.add(t);
  }
  out[f.rel] = { specs, localSpecs, targets: [...targets] };
}
process.stdout.write(JSON.stringify(out));

function linkWorkspaces() {
  const pkgs = [];
  const walk = (d) => {
    for (const e of fs.readdirSync(d, { withFileTypes: true })) {
      if (e.name === 'node_modules' || e.name.startsWith('.')) continue;
      const p = path.join(d, e.name);
      if (e.isDirectory()) walk(p);
      else if (e.name === 'package.json' && d !== repo) {
        try {
          const name = JSON.parse(fs.readFileSync(p, 'utf8')).name;
          if (name) pkgs.push([name, d]);
        } catch {}
      }
    }
  };
  walk(repo);
  for (const [name, dir] of pkgs) {
    const link = path.join(repo, 'node_modules', name);
    if (fs.existsSync(link)) continue;
    fs.mkdirSync(path.dirname(link), { recursive: true });
    fs.symlinkSync(dir, link, 'dir');
  }
}
