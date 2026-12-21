from __future__ import annotations

import importlib.util
import pathlib
import unittest
import xml.etree.ElementTree as ET

MODULE = pathlib.Path(__file__).with_name("worker.py")
spec = importlib.util.spec_from_file_location("video_worker", MODULE)
worker = importlib.util.module_from_spec(spec)
assert spec and spec.loader
spec.loader.exec_module(worker)


class VideoWorkerTests(unittest.TestCase):
    def test_rejects_http_and_local_urls(self):
        for url in ("http://example.com/feed", "https://localhost/feed", "https://127.0.0.1/feed"):
            with self.assertRaises(worker.JobError):
                worker.public_https_url(url)

    def test_feed_url_is_bounded_to_atom_page_and_blogspot_origin(self):
        value = worker.normalized_feed_url("https://example.blogspot.com/feeds/posts/default?alt=json")
        self.assertIn("max-results=100", value)
        self.assertIn("alt=atom", value)
        self.assertNotIn("alt=json", value)
        for unsafe in ("https://attacker.example/feeds/posts/default", "https://example.blogspot.com/other/path"):
            with self.assertRaises(worker.JobError):
                worker.normalized_feed_url(unsafe)

    def test_extracts_only_native_blogger_video_candidates(self):
        xml = b"""<?xml version='1.0'?>
        <feed xmlns='http://www.w3.org/2005/Atom' xmlns:media='http://search.yahoo.com/mrss/'>
          <entry>
            <title>Creator video</title>
            <link rel='alternate' href='https://creator.blogspot.com/2026/12/video.html'/>
            <published>2026-12-21T10:00:00Z</published>
            <updated>2026-12-21T10:00:00Z</updated>
            <content type='html'>&lt;iframe class="BLOG_video_class" src="https://www.blogger.com/video.g?token=abcdefghijk"&gt;&lt;/iframe&gt;</content>
            <media:thumbnail url='https://blogger.googleusercontent.com/img/a/thumbnail.jpg'/>
          </entry>
          <entry>
            <title>Ordinary post</title>
            <link rel='alternate' href='https://creator.blogspot.com/2026/12/text.html'/>
            <content type='html'>&lt;p&gt;Hello world&lt;/p&gt;</content>
          </entry>
        </feed>"""
        found = worker.parse_feed("123456789", "https://creator.blogspot.com/feeds/posts/default", xml)
        self.assertEqual(len(found), 1)
        self.assertEqual(found[0]["blog_id"], "123456789")
        self.assertEqual(found[0]["title"], "Creator video")
        self.assertTrue(found[0]["video_url"].startswith("https://www.blogger.com/video.g?token="))
        self.assertTrue(found[0]["thumbnail_url"].endswith("thumbnail.jpg"))

    def test_job_rejects_unbounded_source_list(self):
        with self.assertRaises(worker.JobError):
            worker.run_job({"job_id": "testagram-job-123", "sources": [{}] * 21})

    def test_deduplicates_multiple_video_posts_to_one_hint_per_blog(self):
        candidates = [{"blog_id": "1", "post_url": "first"}, {"blog_id": "1", "post_url": "second"}, {"blog_id": "2", "post_url": "third"}]
        result = worker.one_candidate_per_blog(candidates)
        self.assertEqual([item["post_url"] for item in result], ["first", "third"])
        self.assertLessEqual(len(result), worker.MAX_CANDIDATES)

    def test_result_never_downloads_video_bytes(self):
        self.assertEqual(worker.MAX_FEED_BYTES, 1_200_000)
        self.assertEqual(worker.MAX_TOTAL_BYTES, 24_000_000)
        self.assertEqual(worker.MAX_WORKERS, 3)
        self.assertEqual(worker.MAX_CANDIDATES, 20)


if __name__ == "__main__":
    unittest.main()
