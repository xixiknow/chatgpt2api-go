package protocol

import "testing"

func TestMarkupSanitizerEntitiesCitesAndRichText(t *testing.T) {
	s := NewMarkupSanitizer()
	citeBlock := "\ue200cite\ue202turn0search1\ue201"
	s.CollectReferences(map[string]any{
		"message": map[string]any{
			"metadata": map[string]any{
				"content_references": []any{
					map[string]any{
						"matched_text": citeBlock,
						"items": []any{
							map[string]any{"url": "https://example.com/article", "title": "Article"},
						},
					},
				},
			},
		},
	})

	raw := `<Text>推荐歌曲 <Bold>` + "\ue200entity[\"song\",\"晴天\",1]\ue201" + `</Bold>` + citeBlock + `<LineBreak/>完成</Text>`
	got := s.Sanitize(raw, true)
	want := "推荐歌曲 **晴天**[[1]](https://example.com/article)\n完成"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestMarkupSanitizerStreamingBuffersIncomplete(t *testing.T) {
	s := NewMarkupSanitizer()
	partial := "hello \ue200entity[\"movie\",\"Inter"
	if got := s.Sanitize(partial, false); got != "hello " {
		t.Fatalf("partial PUA leaked: got %q", got)
	}
	partialTag := "hello <Bo"
	if got := s.Sanitize(partialTag, false); got != "hello " {
		t.Fatalf("partial tag leaked: got %q", got)
	}
	complete := "hello <Bold>world</Bold>"
	if got := s.Sanitize(complete, false); got != "hello **world**" {
		t.Fatalf("complete rich text failed: got %q", got)
	}
}
