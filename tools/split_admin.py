#!/usr/bin/env python3
import os, re
ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DECL_RE = re.compile(r'^(func|type|var|const)\s')
FUNC_RE = re.compile(r'^func\s*(?:\([^)]*\)\s*)?([A-Za-z0-9_]+)\s*\(')
NAMED_DECL_RE = re.compile(r'^(type|var|const)\s+([A-Za-z0-9_]+)')

def parse_imports(header_lines):
    text = "\n".join(header_lines)
    m = re.search(r'import\s*\((.*?)\)', text, re.S)
    specs = []
    for line in m.group(1).splitlines():
        line = line.strip()
        if not line or line.startswith('//'): continue
        parts = line.split()
        if len(parts) == 2: alias, path = parts[0], parts[1].strip('"')
        else: alias, path = None, parts[0].strip('"')
        specs.append((alias, path, alias or path.split('/')[-1]))
    return specs

def filt(specs, body):
    out = []
    for alias, path, name in specs:
        if name in ('_', '.'): continue
        if re.search(r'\b' + re.escape(name) + r'\.', body):
            out.append((alias, path))
    return out

def hdr(pkg, imports):
    out = ["package " + pkg, "", "import ("]
    for alias, path in sorted(imports, key=lambda x: x[1]):
        out.append(('\t%s "%s"' % (alias, path)) if alias else ('\t"%s"' % path))
    out.append(")")
    return "\n".join(out)

path = os.path.join(ROOT, "internal/admin/admin.go")
text = open(path, encoding='utf-8').read()
lines = text.split("\n")
a_start = next(i for i, l in enumerate(lines) if l.startswith("type Activity struct"))
a_end = next(i for i, l in enumerate(lines) if l.startswith("type Admin struct"))
# header end
header_end = 0
in_imp = False
for i, l in enumerate(lines):
    if l.startswith("import ("): in_imp = True
    elif in_imp and l.startswith(")"):
        header_end = i + 1; break
header = lines[:header_end]
specs = parse_imports(header)
act_body = "\n".join(lines[a_start:a_end]).rstrip() + "\n"
open(os.path.join(ROOT, "internal/admin/activity.go"), "w").write(hdr("admin", filt(specs, act_body)) + "\n\n" + act_body)
lines = lines[:header_end] + lines[a_end:]
text = "\n".join(lines)
# now split functions
lines = text.split("\n")
# find header again
lines_h = lines[:header_end]
body = lines[header_end:]
raw = []
for idx, l in enumerate(body):
    if DECL_RE.match(l) and not l.startswith("var (") and not l.startswith("const ("):
        fm = FUNC_RE.match(l); nm = NAMED_DECL_RE.match(l)
        name = fm.group(1) if fm else (nm.group(2) if nm else None)
        if name: raw.append((idx, name))
blocks = []
for idx, name in raw:
    s = idx; j = s - 1
    while j >= 0 and body[j].startswith("//"):
        s = j; j -= 1
    blocks.append((s, name))
mapping = {}
def assign(fname, names):
    for n in names: mapping[n] = "internal/admin/" + fname
assign("handlers_overview.go", ["handleOverview", "previewBuckets", "handleListBuckets", "handleCreateBucket", "refreshAllowedRoots", "handleSharedFolders"])
assign("handlers_objects.go", ["handleListObjects", "handleGetObject", "previewableTypes", "normalizeContentType", "previewableType", "handleArchiveBucket", "writeZipEntry", "handleDeleteObject", "handleUpload", "formatUploadLimit", "contentTypeByExtension"])
assign("handlers_buckets.go", ["handlePatchBucket", "handleDeleteBucket", "handlePatchPolicy"])
assign("handlers_keys.go", ["handleListKeys", "handleCreateKey", "validateKeyBuckets", "handlePatchKey", "handleDeleteKey"])
assign("handlers_settings.go", ["handleGetSettings", "handleCertificates", "handlePatchSettings", "proxyPublicEndpoint", "validateProxySettings", "handlePresign", "handleObjectPresign", "presign", "endpoint"])
assign("handlers_backup.go", ["handleBackup", "addTarFile"])
assigned = {v: [] for v in set(mapping.values())}
starts = [b[0] for b in blocks]
kept = []
for bi, (s, name) in enumerate(blocks):
    e = starts[bi + 1] if bi + 1 < len(starts) else len(body)
    chunk = "\n".join(body[s:e]).rstrip() + "\n"
    if name in mapping: assigned[mapping[name]].append(chunk)
    else: kept.append(chunk)
prefix = "\n".join(body[:starts[0]]).strip("\n")
for fname, chunks in assigned.items():
    content = "\n".join(chunks)
    open(os.path.join(ROOT, fname), "w").write(hdr("admin", filt(specs, content)) + "\n\n" + content)
main_content = (prefix + "\n\n" if prefix else "") + "\n".join(kept)
open(path, "w").write(hdr("admin", filt(specs, main_content)) + "\n\n" + main_content)
print("admin split ok")
