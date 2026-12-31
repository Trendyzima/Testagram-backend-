package main

import "testing"

func TestSocialReplyRequestHashStableAndScoped(t *testing.T) {
	parent := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	first, err := socialReplyRequestHash("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", &parent, "Hello")
	if err != nil {
		t.Fatal(err)
	}
	second, err := socialReplyRequestHash("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", &parent, "Hello")
	if err != nil {
		t.Fatal(err)
	}
	changedBody, err := socialReplyRequestHash("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", &parent, "Hello again")
	if err != nil {
		t.Fatal(err)
	}
	changedParent, err := socialReplyRequestHash("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", nil, "Hello")
	if err != nil {
		t.Fatal(err)
	}
	changedPost, err := socialReplyRequestHash("cccccccc-cccc-4ccc-8ccc-cccccccccccc", &parent, "Hello")
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("identical reply requests must hash identically")
	}
	if first == changedBody || first == changedParent || first == changedPost {
		t.Fatal("post, parent and content must all be covered by the request hash")
	}
}
