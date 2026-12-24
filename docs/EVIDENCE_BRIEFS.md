# Evidence briefs and declaration lookup

Use `rkc locate` for an exact function or method name. Use `rkc brief` when a report needs selected claims from source files without distributing the files themselves. Both commands support a directory atlas or the existing SQLite selectors. Neither runs a model or launches repository programs.

## Resolve declarations in a batch

```sh
rkc locate --dir .rkc --language go --limit 5 Open Close
rkc locate --dir .rkc --json Open Close
```

Pass 1–512 case-sensitive short or qualified names. The optional language filter ignores case. A single walk of the compiled nodes finds functions and methods with a path, a positive starting line and evidence IDs. The response preserves request order and repeated names. Each result reports the total before truncation and a status of `unique`, `ambiguous` or `missing`. Matches sort by path, range, then ID. The default limit is 20 per name and the permitted range is 1–1000. Tests may contain additional matching declarations. Use an exact qualified name to narrow an ambiguous result.

A missing result means that the selected atlas contains no such cited declaration. Check analyzer coverage before concluding a definition is absent. Batch related queries to amortize snapshot loading. The JSON output includes the snapshot ID and an array of results with the query, status, total, truncation flag and matches.

## Compile selected measurements

For a small example, put a file named `scores.json` in a folder called `trial`. Give it this content.

```json
{"correct": 17, "total": 20}
```

Create a trusted Markdown template called `report.md` beside that folder.

```markdown
# Verification sample

The runner passed {{num Run /correct}} of {{num Run /total}} checks
({{pct Run /correct /total 1}}). {{cite Run}}
{{check Run /total 20}}
```

Run the following in a supported scan environment.

```sh
rkc scan --no-python --out trial-atlas trial
rkc brief --dir trial-atlas --root trial --template report.md --source Run=scores.json --check
rkc brief --dir trial-atlas --root trial --template report.md --source Run=scores.json --out packet
```

The output contains `Brief.md` and `Brief-Sources.md`. The first contains the authored narrative with 85.0% computed from integer counts. The second contains the snapshot identity, selected file digests, referenced fields and ranges in first-use order. Use `--prefix` to change the base name. Use a fresh directory outside the atlas. Validation happens before publication. An I/O failure can leave incomplete output, so use files only after a successful exit.

Bind additional artifacts by repeating `--source Name=relative/path`. Names and the output prefix use up to 64 ASCII letters, digits, underscores and hyphens, beginning with a letter or digit. Only selected text files in the verified atlas can supply values. RKC rejects symlinks, source size or SHA-256 drift, unknown directives, ambiguous JSON objects and mismatched assertions. Recompile the atlas after a source edit. With a database, use `--database FILE` and either `--snapshot ID` or `--repository ID` in place of `--dir`. Supply the matching source tree with `--root`.

| Syntax | Behaviour |
| --- | --- |
| `{{cite ID}}` | Emit a short source label |
| `{{lines ID 2 5}}` | Validate and cite inclusive one-based line bounds |
| `{{num ID /items/0/count}}` | Insert a numeric value without floating-point conversion |
| `{{count ID /rows}}` | Count direct array elements or object members without exposing their contents |
| `{{pct ID /correct /total 2}}` | Divide nonnegative integer counts and round half up to 0–6 decimals |
| `{{check ID /total 500}}` | Require an exact numeric spelling without inserting text |

Pointers use RFC 6901 escaping. The directive grammar accepts nonempty pointers without whitespace or delimiter sequences. It reserves double braces even in code blocks. Each percentage requires a positive total and a numerator no greater than the total. A check compares the numeric spelling, so 4 and 4.0 differ.

Split a long template at `<!-- rkc:section -->`. RKC packs complete sections in input order and keeps each source entry intact. A single oversized section or entry fails. `--max-bytes` defaults to 4,000,000 bytes per file including headings and spacers. `--max-sources` defaults to 100 entries per register part. Numbered parts appear only if a split is needed. The template limit is 4,000,000 bytes with up to 4,096 directives, 1,024 bytes per directive, 16 MiB per source, 96 MiB of selected input and 512 MiB of cumulative JSON scans. Repeat lookups reuse the prior value.

## Review before sharing

Use a template you control. Raw file bodies stay out of both products. Field names, numbers and file paths can still disclose sensitive information. Use `--omit-paths` to suppress paths, review the Markdown, and keep the register private when appropriate. RKC rejects likely credentials in templates and finished output. Detection cannot catch every sensitive value. A line reference validates bounds. Its relevance to a sentence, the interpretation of a metric and source permissions remain editorial decisions.
