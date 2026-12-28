# Files that change together

`sprout impact` and `sprout context` name files that were in at least half of
the commits to a file, and in three or more. This checks how often that's
right, on real histories:

```sh
python3 tools/history/run.py
```

It replays the last 40% of each repository's commits. For every file in a
commit, it asks which files usually change with it, going only by the commits
before, and looks whether they were in that commit too. The repositories are
pinned in `run.py`.

| Repository | Files asked about | Had an answer | Of the files named, changed too |
|---|---:|---:|---:|
| bubbletea | 1,561 | 49% | 77% (1,133/1,464) |
| cli | 2,802 | 39% | 62% (1,280/2,052) |
| click | 1,780 | 26% | 65% (497/760) |
| full-stack-fastapi-template | 770 | 43% | 67% (446/664) |
| ky | 836 | 59% | 63% (700/1,112) |
| ripgrep | 1,460 | 21% | 36% (269/742) |
| starlight | 2,316 | 38% | 82% (2,504/3,068) |
| **All** | 11,525 | 38% | 69% (6,829/9,862) |

So it's a prompt to look, not a list of what must change, and it depends on
how a project commits: in ripgrep it's wrong more often than right.
