package main

import (
	"strings"
	"testing"

	"github.com/mmcdole/gofeed/v2"
)

func TestItemBody(t *testing.T) {
	if got := itemBody(&gofeed.Item{Description: "Summary", Content: "Content"}, 100); got != "Summary" {
		t.Errorf("expected the summary, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Description: " ", Content: "Content"}, 100); got != "Content" {
		t.Errorf("expected the content, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: "Title"}, 100); got != "" {
		t.Errorf("a summary that repeats the title should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: " Title ", Description: "<p>  Title  </p>"}, 100); got != "" {
		t.Errorf("the markup and the spaces around a repeated title should not keep it, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: `<p><img src="https://example.com/thumb.png" width="60" height="60" align="left" />Title</p><br clear="left" />`}, 100); got != "" {
		t.Errorf("a summary that is a thumbnail and the title should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Content: "Title"}, 100); got != "" {
		t.Errorf("content that repeats the title should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: "Title", Content: "<p>The article body</p>"}, 100); got != "<p>The article body</p>" {
		t.Errorf("a summary that repeats the title should give way to fuller content, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: "Title", Content: "Title"}, 100); got != "" {
		t.Errorf("a summary and content that both repeat the title should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "A  title", Description: "<p>A title</p>"}, 100); got != "" {
		t.Errorf("whitespace inside a repeated title should not keep it, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Tom & Jerry", Description: "<p>Tom &amp; Jerry</p>"}, 100); got != "" {
		t.Errorf("an entity in the title should be compared decoded, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: "<p>Title and more</p>"}, 100); got != "<p>Title and more</p>" {
		t.Errorf("a summary that adds to the title should be kept, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Description: " [&hellip;]", Content: "Content"}, 100); got != " [&hellip;]" {
		t.Errorf("the marker is dropped in postText, so a marker-only summary passes through as-is, got %q", got)
	}
}

func TestItemBodySimilarity(t *testing.T) {
	title := "先週の旅行で撮った可愛い猫の画像をまとめて貼っていくスレッドです"
	// サイトの「続きを読む」のリンクで包んだタイトル。タイトルより 8 文字多く、似かたは
	// ちょうど 80%
	wrapper := "<p><a href=\"https://example.com/1\">「" + title + "」の続きを見る</a></p>"
	if got := itemBody(&gofeed.Item{Title: title, Description: wrapper}, 80); got != "" {
		t.Errorf("a summary at the threshold should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: title, Description: wrapper}, 81); got != wrapper {
		t.Errorf("a summary one percent below the threshold should be kept, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: title, Description: wrapper}, 100); got != wrapper {
		t.Errorf("at 100 only an exact repeat should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: "Title"}, 0); got != "Title" {
		t.Errorf("a threshold of 0 should turn the check off, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: title, Description: "<p>猫の画像をたくさん集めました</p>"}, 80); got != "<p>猫の画像をたくさん集めました</p>" {
		t.Errorf("a summary that says something else should be kept, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: title, Description: wrapper, Content: "<p>The article body</p>"}, 80); got != "<p>The article body</p>" {
		t.Errorf("a summary that repeats the title should give way to fuller content, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "abcd", Description: "abcde"}, 100); got != "abcde" {
		t.Errorf("at 100 near-equal text should be kept, got %q", got)
	}
}

func TestSimilarity(t *testing.T) {
	cases := []struct {
		name string
		a, b string
		want int
	}{
		{"equal", "abc", "abc", 100},
		{"both empty", "", "", 100},
		{"one insertion", "abc", "abcd", 75},
		{"one replacement", "abc", "abd", 66},
		{"no overlap", "abc", "xyz", 0},
		{"empty against text", "", "abc", 0},
		{"characters not bytes", "abあ", "abい", 66},
	}
	for _, c := range cases {
		if got := similarity([]rune(c.a), []rune(c.b)); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

func TestTruncateText(t *testing.T) {
	cases := []struct {
		name string
		text string
		max  int
		want string
	}{
		{"short", "abc def", 100, "abc def"},
		{"exact", "abcdef", 6, "abcdef"},
		{"cut at space", "abc def ghi", 10, "abc def…"},
		{"space right after the limit", "abc def ghi", 7, "abc def…"},
		{"no space near the end", "abcdefghij", 5, "abcde…"},
		{"multibyte", "あいうえおかきくけこ", 5, "あいうえお…"},
	}
	for _, c := range cases {
		if got := truncateText(c.text, c.max); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestPostTitle(t *testing.T) {
	long := strings.Repeat("た", 40)
	if got := postTitle("短いタイトル", 30); got != "短いタイトル" {
		t.Errorf("a title that fits should be kept, got %q", got)
	}
	if got := postTitle(long, 30); got != strings.Repeat("た", 30)+"…" {
		t.Errorf("a long title should be cut with an ellipsis, got %q", got)
	}
	if got := postTitle("once upon a time and more", 14); got != "once upon a…" {
		t.Errorf("a cut should fall at a word boundary, got %q", got)
	}
	if got := postTitle(long, 0); got != long {
		t.Errorf("a max of 0 should keep the whole title, got %q", got)
	}
	if got := postTitle(long, -1); got != long {
		t.Errorf("a negative max should keep the whole title, got %q", got)
	}
}

func TestEncodeAttachmentText(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{"brackets that break link syntax", "学校ある!(生徒)][画像]テスト", "学校ある!(生徒)&#93;&#91;画像&#93;テスト"},
		{"ampersand", "A&B", "A&#38;B"},
		{"emphasis characters", "*太字*_斜体_`コード`~取り消し~", "&#42;太字&#42;&#95;斜体&#95;&#96;コード&#96;&#126;取り消し&#126;"},
		{"angle brackets and backslash", `<a href="x">\`, "&#60;a href=\"x\"&#62;&#92;"},
		{"plain text is kept", "のっぺらぼうの王子様", "のっぺらぼうの王子様"},
		{"digits and spaces are kept", "第1回 2026-12-15", "第1回 2026-12-15"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := encodeAttachmentText(c.text); got != c.want {
				t.Errorf("encodeAttachmentText(%q) = %q, want %q", c.text, got, c.want)
			}
		})
	}
}

func TestPostText(t *testing.T) {
	cases := []struct {
		name string
		body string
		max  int
		want string
	}{
		{"fits keeps the link", `<p>see <a href="https://example.com/">the page</a></p>`, 100, "see [the page](https://example.com/)"},
		{"no limit keeps the link", `<p>see <a href="https://example.com/">the page</a> and more</p>`, 0, "see [the page](https://example.com/) and more"},
		{"cut drops the link", `<p>see <a href="https://example.com/">the long page</a> and more</p>`, 14, "see the long…"},
		{"cut escapes markdown", "tag_a tag_b *tag_c* tag_d", 12, `tag\_a tag\_b…`},
		// Web クライアントは < の前のバックスラッシュを見せてしまうので、< は文字参照にする。
		// & と \（英字の前で見えてしまう）も同じ
		{"cut writes < as a character reference", "&lt;4396&gt; システムサポ 1421 +10 システムサポート", 24, `&#60;4396\> システムサポ 1421 \+10…`},
		{"cut writes & and backslash as character references", `AT&amp;T &amp;lt; C:\Users and more`, 20, `AT&#38;T &#38;lt; C:&#92;Users…`},
		{"code marker keeps only the code", "&lt;%%%999Z%%%&gt; テスト商事 500カ -ストップ高", 100, `&lt;999Z&gt; テスト商事 500カ -ストップ高`},
		{"cut code marker keeps only the code", "&lt;%%%999Z%%%&gt; テスト商事 500カ -ストップ高買い気配", 20, `&#60;999Z\> テスト商事 500カ…`},
		{"blocks do not run together", "<p>one</p><p>two three four</p>", 9, "one two…"},
		{"scripts are not text", "<script>var x</script><p>hello world again</p>", 12, "hello world…"},
		{"fits removes the image but keeps text", `<p>hi<a href="https://example.com/"><img src="https://example.com/a.png" alt="a"></a> there</p>`, 100, "hi there"},
		{"image-only summary becomes empty text", `<p><img src="https://example.com/thumb.png" /></p>`, 100, ""},
		{"image-only summary with the read-more marker becomes empty text", `<p><img src="https://example.com/thumb.png" /></p> [&#8230;]`, 100, ""},
		{"trailing read-more marker with the spaces around it is dropped", "Text [&hellip;] ", 100, "Text"},
		{"read-more marker inside the text is part of it", "The [&#8230;] stands for the end", 100, `The \[…] stands for the end`},
		{"Rakuten summary keeps only its text", `<div><a href="https://books.rakuten.co.jp/rb/18928146/"><img src="https://tshop.r10s.jp/book/cabinet/0374/4912171180374.jpg?fitin=128:128" border="0" /></a></div><p>出版社名：新潮社／発売日：2026年12月28日／990 円（税込）／送料無料</p>`, 100, "出版社名：新潮社／発売日：2026年12月28日／990 円（税込）／送料無料"},
		{"cut removes the image and truncates text", `<p><img src="https://example.com/a.png">hello world again</p>`, 12, "hello world…"},
		{"removes embedded media", `<p>before</p><iframe src="https://example.com/embed">video</iframe><p>after</p>`, 100, "before\n\nafter"},
	}
	for _, c := range cases {
		got, err := postText(c.body, c.max)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want {
			t.Errorf("%s: got %q; want %q", c.name, got, c.want)
		}
	}
}
