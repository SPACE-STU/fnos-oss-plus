#!/usr/bin/env python3
import os, re, sys, io

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

DECL_RE = re.compile(r'^(func|type|var|const)\s')
FUNC_RE = re.compile(r'^func\s*(?:\([^)]*\)\s*)?([A-Za-z0-9_]+)\s*\(')
NAMED_DECL_RE = re.compile(r'^(type|var|const)\s+([A-Za-z0-9_]+)')

def parse_imports(header_lines):
    text = "\n".join(header_lines)
    m = re.search(r'import\s*\((.*?)\)', text, re.S)
    specs = []
    if m:
        for line in m.group(1).splitlines():
            line = line.strip()
            if not line or line.startswith('//'):
                continue
            parts = line.split()
            if len(parts) == 2:
                alias, path = parts[0], parts[1].strip('"')
            else:
                alias, path = None, parts[0].strip('"')
            name = alias or path.split('/')[-1]
            specs.append((alias, path, name))
    else:
        for mm in re.finditer(r'^import\s+(["\w]+)\s+"([^"]+)"', text, re.M):
            alias, path = mm.group(1), mm.group(2)
            name = alias if alias != '.' else path.split('/')[-1]
            specs.append((None if alias in ('_','.') else alias, path, name))
    return specs

def filter_imports(specs, body):
    keep = []
    for alias, path, name in specs:
        if name in ('_', '.'):
            continue
        if re.search(r'\b' + re.escape(name) + r'\.', body):
            keep.append((alias, path))
    return keep

def render_header(pkg, imports):
    out = ["package " + pkg, "", "import ("]
    for alias, path in sorted(imports, key=lambda x: x[1]):
        if alias:
            out.append('\t%s "%s"' % (alias, path))
        else:
            out.append('\t"%s"' % path)
    out.append(")")
    out.append("")
    return "\n".join(out)

def split_file(relpath, pkg, mapping, remove_ranges=None):
    path = os.path.join(ROOT, relpath)
    lines = open(path, encoding='utf-8').read().split("\n")
    header_end = 0
    in_import = False
    for i, l in enumerate(lines):
        if l.startswith("import ("):
            in_import = True
        elif in_import and l.startswith(")"):
            in_import = False
            header_end = i + 1
            break
        elif not in_import and l.startswith("import "):
            header_end = i + 1
    header = lines[:header_end]
    specs = parse_imports(header)
    body_lines = lines[header_end:]
    # find decl starts in body
    raw_starts = []
    for idx, l in enumerate(body_lines):
        if DECL_RE.match(l):
            name = None
            fm = FUNC_RE.match(l)
            if fm:
                name = fm.group(1)
            else:
                nm = NAMED_DECL_RE.match(l)
                if nm:
                    name = nm.group(2)
            if l.startswith("var (") or l.startswith("const ("):
                continue
            raw_starts.append((idx, name))
    blocks = []
    for k, (idx, name) in enumerate(raw_starts):
        s = idx
        # attach contiguous comment/blank block above
        j = s - 1
        while j >= 0:
            prev = body_lines[j]
            if prev.startswith("//"):
                s = j
                j -= 1
            else:
                break
        blocks.append([s, name])
    assigned = {v: [] for v in set(mapping.values())}
    keep_body = []
    prefix_end = None
    # compute end for each block
    starts = [b[0] for b in blocks]
    for bi, (s, name) in enumerate(blocks):
        e = starts[bi + 1] if bi + 1 < len(starts) else len(body_lines)
        text = "\n".join(body_lines[s:e]).rstrip() + "\n"
        if name in mapping:
            assigned[mapping[name]].append(text)
        else:
            keep_body.append((s, e))
    # prefix before first block
    first = starts[0] if starts else len(body_lines)
    prefix = "\n".join(body_lines[:first]).strip("\n")
    kept = []
    for s, e in keep_body:
        kept.append("\n".join(body_lines[s:e]).rstrip() + "\n")
    # write target files
    for fname, texts in assigned.items():
        content = "\n".join(texts)
        imports = filter_imports(specs, content)
        hdr = render_header(pkg, imports)
        open(os.path.join(ROOT, fname), "w", encoding='utf-8').write(hdr + "\n" + content)
    # rewrite main file
    main_content = (prefix + "\n\n" if prefix else "") + "\n".join(kept)
    imports = filter_imports(specs, main_content)
    hdr = render_header(pkg, imports)
    open(path, "w", encoding='utf-8').write(hdr + "\n" + main_content)
    print("split", relpath, "->", {k: len(v) for k, v in mapping.items()})

# ---------------- store
split_file("internal/store/store.go", "store", {
    "CreateBucket": "internal/store/bucket.go",
    "CreateBucketAt": "internal/store/bucket.go",
    "ensureRootUsable": "internal/store/bucket.go",
    "GetBucket": "internal/store/bucket.go",
    "ListBuckets": "internal/store/bucket.go",
    "SetBucketPolicy": "internal/store/bucket.go",
    "SetBucketRoot": "internal/store/bucket.go",
    "DeleteBucket": "internal/store/bucket.go",
    "blobPath": "internal/store/blob.go",
    "BlobPath": "internal/store/blob.go",
    "BucketUsage": "internal/store/blob.go",
    "cachedUsage": "internal/store/blob.go",
    "cacheUsage": "internal/store/blob.go",
    "TempFile": "internal/store/blob.go",
    "SaveObjectFile": "internal/store/blob.go",
    "saveObjectBlob": "internal/store/blob.go",
    "copyFile": "internal/store/blob.go",
    "GetObject": "internal/store/blob.go",
    "getObjectBlob": "internal/store/blob.go",
    "OpenObject": "internal/store/blob.go",
    "DeleteObject": "internal/store/blob.go",
    "ListObjects": "internal/store/blob.go",
    "listObjectsIndex": "internal/store/blob.go",
    "randomID": "internal/store/multipart.go",
    "CreateUpload": "internal/store/multipart.go",
    "GetUpload": "internal/store/multipart.go",
    "ListUploads": "internal/store/multipart.go",
    "PutPart": "internal/store/multipart.go",
    "ListParts": "internal/store/multipart.go",
    "PartPath": "internal/store/multipart.go",
    "AbortUpload": "internal/store/multipart.go",
    "CompleteUpload": "internal/store/multipart.go",
    "sumParts": "internal/store/multipart.go",
    "CreateKey": "internal/store/keys.go",
    "CreateKeyScoped": "internal/store/keys.go",
    "SetKeyScope": "internal/store/keys.go",
    "normalizeBuckets": "internal/store/keys.go",
    "ListKeys": "internal/store/keys.go",
    "GetKey": "internal/store/keys.go",
    "SetKeyEnabled": "internal/store/keys.go",
    "TouchKey": "internal/store/keys.go",
    "DeleteKey": "internal/store/keys.go",
    "EnsureDefaultKey": "internal/store/keys.go",
    "Settings": "internal/store/settings.go",
    "SaveSettings": "internal/store/settings.go",
    "Stats": "internal/store/stats.go",
    "invalidateStats": "internal/store/stats.go",
})

# usageEntry type stays in blob.go: patch manually after? move type usageEntry
# ---------------- s3
split_file("internal/s3/handler.go", "s3", {
    "handleListBuckets": "internal/s3/bucket.go",
    "handleCreateBucket": "internal/s3/bucket.go",
    "handleDeleteBucket": "internal/s3/bucket.go",
    "handleGetLocation": "internal/s3/bucket.go",
    "handleGetVersioning": "internal/s3/bucket.go",
    "handlePutVersioning": "internal/s3/bucket.go",
    "handleGetACL": "internal/s3/bucket.go",
    "handleGetCORS": "internal/s3/bucket.go",
    "handleListUploads": "internal/s3/bucket.go",
    "handleListObjects": "internal/s3/list.go",
    "objectFromRequest": "internal/s3/object.go",
    "handlePutObject": "internal/s3/object.go",
    "handleGetObject": "internal/s3/object.go",
    "handleCopyObject": "internal/s3/object.go",
    "handleDeleteObject": "internal/s3/object.go",
    "handleDeleteObjects": "internal/s3/object.go",
    "handleCreateUpload": "internal/s3/multipart.go",
    "handleUploadPart": "internal/s3/multipart.go",
    "handleCompleteUpload": "internal/s3/multipart.go",
    "handleAbortUpload": "internal/s3/multipart.go",
    "handleListParts": "internal/s3/multipart.go",
})
