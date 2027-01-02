import hashlib
import tempfile
import unittest
from pathlib import Path
from browser_asset_binding import Refuse, asset_paths, page_digest, source_binding, verify_live

class BrowserBindingTests(unittest.TestCase):
    def test_qualified_new_assets_not_previous_literals(self):
        html=b'<script src="/assets/new.js"></script><link rel="stylesheet" href="/assets/new.css">'
        data={"/assets/new.js":b"new js", "/assets/new.css":b"new css"}
        binding={"source":"a"*40,"index_sha256":page_digest(html),"assets":{p:hashlib.sha256(b).hexdigest() for p,b in data.items()}}
        self.assertEqual(verify_live(binding,"a"*40,html,data.__getitem__),sorted(data))
        with self.assertRaisesRegex(Refuse, "entry HTML differs"):
            verify_live(binding, "a"*40, b"<p>Different page</p>" + html, lambda _: self.fail("unexpected fetch"))
        with self.assertRaisesRegex(Refuse, "regenerate the binding"):
            verify_live({"source": binding["source"], "assets": binding["assets"]}, "a"*40, html, lambda _: self.fail("unexpected fetch"))
        with self.assertRaisesRegex(Refuse, "source binding differs"):verify_live(binding,"b"*40,html,data.__getitem__)
        with self.assertRaisesRegex(Refuse, "served asset paths differ from qualified source"):verify_live(binding,"a"*40,html.replace(b"new.js",b"old.js"),data.__getitem__)
        with self.assertRaisesRegex(Refuse, "served asset bytes differ from qualified source"):verify_live(binding,"a"*40,html,lambda p:b"wrong")
    def test_only_the_title_and_link_preview_may_differ_from_the_build(self):
        preview = (b'<title>Tools &amp; toys</title><meta name="description" content="Made for &lt;everyone&gt;." />'
                   b'<meta property="og:type" content="website" /><meta property="og:site_name" content="FireController" />'
                   b'<meta property="og:title" content="Tools &amp; toys" /><meta property="og:description" content="Made for &lt;everyone&gt;." />'
                   b'<meta name="twitter:card" content="summary" />')
        built = b'<head><title>FireController</title><script src="/assets/a.js"></script><link rel="stylesheet" href="/assets/a.css"></head>'
        served = built.replace(b"<title>FireController</title>", preview)
        data = {"/assets/a.js": b"js", "/assets/a.css": b"css"}
        binding = {"source": "a"*40, "index_sha256": page_digest(built), "assets": {p: hashlib.sha256(b).hexdigest() for p, b in data.items()}}
        self.assertEqual(verify_live(binding, "a"*40, served, data.__getitem__), sorted(data))
        for wrong in (served.replace(b"</head>", b"<script>alert(1)</script></head>"), served.replace(b"</head>", b"</head><p>Old build</p>"),
                      served.replace(b"<head>", b'<head><meta http-equiv="refresh" content="0" />'),
                      served.replace(preview, preview + b'<meta http-equiv="refresh" content="0" />'), served + preview):
            with self.subTest(wrong=wrong), self.assertRaisesRegex(Refuse, "entry HTML differs"):
                verify_live(binding, "a"*40, wrong, lambda _: self.fail("unexpected fetch"))
        with self.assertRaisesRegex(Refuse, "served asset paths differ"):
            verify_live(binding, "a"*40, served.replace(b"a.js", b"old.js"), data.__getitem__)
        with self.assertRaisesRegex(Refuse, "served asset bytes differ"):
            verify_live(binding, "a"*40, served, lambda p: b"old build")

    def test_stylesheet_relation_uses_case_insensitive_html_tokens(self):
        html = (b'<script src="/assets/app.js"></script>'
                b'<link rel="StyleSheet" href="/assets/app.css">'
                b'<link rel="alternate\tSTYLESHEET\n" href="/assets/theme.css">'
                b'<link rel="icon" href="/favicon.ico"><link rel href="/help">')
        data = {"/assets/app.js": b"app", "/assets/app.css": b"style", "/assets/theme.css": b"theme"}
        revision = "a" * 40
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "index.html").write_bytes(html)
            (root / "assets").mkdir()
            for path, contents in data.items():
                (root / path.lstrip("/")).write_bytes(contents)
            binding = source_binding(root, revision)
        self.assertEqual(set(binding["assets"]), set(data))
        self.assertEqual(verify_live(binding, revision, html, data.__getitem__), sorted(data))

    def test_live_refuses_base_elements_before_fetching_assets(self):
        html = b'<script src="/assets/app.js"></script><link rel="stylesheet" href="/assets/app.css">'
        data = {"/assets/app.js": b"js", "/assets/app.css": b"css"}
        revision = "a" * 40
        binding = {"source": revision, "index_sha256": page_digest(html), "assets": {path: hashlib.sha256(body).hexdigest() for path, body in data.items()}}
        self.assertEqual(verify_live(binding, revision, html, data.__getitem__), sorted(data))

        def unexpected_fetch(path):
            self.fail("asset fetch occurred before rejecting unsupported HTML")

        for base in (b'<base href="/">', b'<BASE>'):
            with self.subTest(base=base), self.assertRaisesRegex(Refuse, "base elements are not supported"):
                verify_live(binding, revision, base + html, unexpected_fetch)

    def test_duplicate_asset_attributes_are_refused(self):
        script = b'<script src="/assets/app.js"></script>'
        style = b'<link rel="stylesheet" href="/assets/app.css">'
        self.assertEqual(asset_paths(script + style), ["/assets/app.css", "/assets/app.js"])
        for html in (
            b'<script src="/assets/app.js" SRC="/assets/app.js"></script>' + style,
            script + b'<link rel="stylesheet" href="/assets/app.css" href="/assets/app.css">',
            script + b'<link rel="stylesheet" rel="stylesheet" href="/assets/app.css">',
        ):
            with self.subTest(html=html), self.assertRaisesRegex(Refuse, "duplicate attribute"):
                asset_paths(html)

    def test_unsafe_missing_duplicate_refused(self):
        for html, reason in [(b'', 'missing executable or style asset'),
                             (b'<script src="https://other/a.js"></script>', 'unexpected executable/style asset path'),
                             (b'<script src="/assets/../a.js"></script>', 'unexpected executable/style asset path'),
                             (b'<script src="/assets/a.js"></script><script src="/assets/a.js"></script>', 'duplicate asset')]:
            with self.subTest(html=html), self.assertRaisesRegex(Refuse, reason):asset_paths(html)

    def test_binding_reads_the_built_stage_and_refuses_missing_assets(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp)
            (root/"assets").mkdir()
            (root/"index.html").write_bytes(b'<script src="/assets/a.js"></script><link rel="stylesheet" href="/assets/a.css">')
            (root/"assets"/"a.js").write_bytes(b"js")
            with self.assertRaisesRegex(Refuse, r"built browser asset missing: assets/a\.css"):source_binding(root,"a"*40)  # a.css missing
            (root/"assets"/"a.css").write_bytes(b"css")
            self.assertEqual(source_binding(root,"a"*40)["source"],"a"*40)
            self.assertEqual(source_binding(root,"a"*40)["index_sha256"], page_digest((root/"index.html").read_bytes()))
            self.assertEqual(source_binding(root,"a"*40)["assets"],{"/assets/a.css":hashlib.sha256(b"css").hexdigest(),"/assets/a.js":hashlib.sha256(b"js").hexdigest()})
            with self.assertRaisesRegex(Refuse, "full immutable source revision required"):source_binding(root,"HEAD")

if __name__=="__main__":unittest.main()
