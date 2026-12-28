"""Do the files Sprout says "usually changed in the same commits" really do?

    python3 tools/history/run.py

Replays real histories: for the last 40% of each repository's commits, takes
every file of a commit of 2 to 15 files, asks which files usually change with
it going only by earlier commits, and checks the answer against the commit.
The rule is together.go's; keep the two the same. Needs git and Python 3.9+;
fetches commits and folders, not file contents, into tools/history/.cache.
"""

import collections
import os
import subprocess

HERE = os.path.dirname(os.path.abspath(__file__))
REPOS = {
    "https://github.com/charmbracelet/bubbletea": "5fa601554ac54b88b389c6a313866229d1f07bac",
    "https://github.com/cli/cli": "0c8853fe5d5b5ec65e967daaf026b1f8ea130771",
    "https://github.com/pallets/click": "fb0a8e1a6283e5267478120a6cc0a01909fff3b0",
    "https://github.com/fastapi/full-stack-fastapi-template": "7578e890e346fad139e34ce8900fd6b72ef7ccb1",
    "https://github.com/sindresorhus/ky": "1feef4d0774c3704a5bf1e36f3c9f4e10367b72a",
    "https://github.com/BurntSushi/ripgrep": "496a9db8afade4e21334133af92fabff15f7cf4e",
    "https://github.com/withastro/starlight": "4958a7d78099cb9f0e398e575a2843e138c7efdd",
}
BACK, SHARED, SHARE, LIST, SWEEPING = 1000, 3, 0.5, 5, 20
GENERATED = ("package-lock.json", "yarn.lock", "pnpm-lock.yaml", "bun.lock", "go.sum", "Cargo.lock", "uv.lock", "poetry.lock")
CHANGELOGS = ("changelog", "changes", "history", "news", "releases")


def git(*args, cwd=None):
    return subprocess.run(["git", *args], cwd=cwd, check=True, capture_output=True, text=True, errors="replace").stdout


def commits(url, rev):
    d = os.path.join(HERE, ".cache", url.rsplit("/", 1)[1])
    if not os.path.exists(d):
        git("clone", "-q", "--filter=blob:none", "--no-checkout", url, d)
    out = git("log", "-n", "3000", "--no-merges", "--no-renames", "--format=%x1e", "--name-only", "-z", rev, cwd=d)
    split = ([p.strip("\n") for p in c.split("\0") if p.strip("\n")] for c in out.split("\x1e"))
    return [c for c in split if c][::-1]  # oldest first


def skipped(p):
    base = os.path.basename(p)
    return base in GENERATED or base.lower().split(".")[0] in CHANGELOGS


def replay(history):
    n = collections.Counter()
    touched, both = collections.Counter(), collections.defaultdict(collections.Counter)

    def count(files, by):
        if len(files) <= SWEEPING:
            for a in files:
                touched[a] += by
                for b in files:
                    if a != b:
                        both[a][b] += by

    for i, files in enumerate(history):
        if i >= len(history) * 0.6 and 2 <= len(files) <= 15:
            for a in files:
                hits = [(k / touched[a], k, b) for b, k in both[a].items() if k >= SHARED and k >= SHARE * touched[a] and not skipped(b)]
                said = {b for _, _, b in sorted(hits, key=lambda h: (-h[0], -h[1], h[2]))[:LIST]}
                n["asked"] += 1
                n["answered"] += bool(said)
                n["said"] += len(said)
                n["right"] += len(said & set(files))
        count(files, 1)
        if i >= BACK:
            count(history[i - BACK], -1)
    return n


def row(name, n):
    return f"| {name} | {n['asked']:,} | {n['answered'] / n['asked']:.0%} | {n['right'] / n['said']:.0%} ({n['right']:,}/{n['said']:,}) |"


print("| Repository | Files asked about | Had an answer | Of the files named, changed too |\n|---|---:|---:|---:|")
total = collections.Counter()
for url, rev in REPOS.items():
    n = replay(commits(url, rev))
    total += n
    print(row(url.rsplit("/", 1)[1], n))
print(row("**All**", total))
