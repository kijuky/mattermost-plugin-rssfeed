package main

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	html2md "github.com/JohannesKaufmann/html-to-markdown/v2"
	"github.com/mmcdole/gofeed/v2"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// itemBody は項目の要約（RSS の description、Atom の summary）を返し、要約が無ければ全文を返す。
// 要約がタイトルの繰り返しなら、全文がタイトルより多くを語るときは全文に替え、どちらも
// 繰り返しなら空にする。同じタイトルを投稿に 2 度出さないため。
func itemBody(item *gofeed.Item, threshold int) string {
	summary, content := item.Description, item.Content
	if strings.TrimSpace(summary) == "" {
		summary, content = content, summary
	}
	if !repeatsTitle(item.Title, summary, threshold) {
		return summary
	}
	if strings.TrimSpace(content) != "" && !repeatsTitle(item.Title, content, threshold) {
		return content
	}
	return ""
}

// repeatsTitle は、HTML の本文がタイトルを繰り返しているだけかどうかを返す。threshold は
// 繰り返しと見なす似かたで、0〜100 の百分率。100 は完全な一致だけ、それより低いと
// 「続きを読む」のリンクで包んだタイトルのような近いものも含む。0 以下は判定しない。
func repeatsTitle(title, body string, threshold int) bool {
	if threshold <= 0 {
		return false
	}
	titleText, bodyText := plainText(title), plainText(body)
	if titleText == bodyText {
		return true
	}
	if threshold >= 100 {
		return false
	}
	titleRunes, bodyRunes := []rune(titleText), []rune(bodyText)
	// 距離は長さの差より小さくならないので、似かたは「短いほう / 長いほう」を超えない。
	// それでも threshold に届かないなら、距離を計算するまでもない。
	long, short := max(len(titleRunes), len(bodyRunes)), min(len(titleRunes), len(bodyRunes))
	if short*100 < threshold*long {
		return false
	}
	return similarity(titleRunes, bodyRunes) >= threshold
}

// similarity は、2 つの文の似かたを 0〜100 で返す。レーベンシュタイン距離を長いほうの文字数で
// 割る。バイトではなく文字で数えるので、どの文字体系でも同じに比べられる。
func similarity(a, b []rune) int {
	long := max(len(a), len(b))
	if long == 0 {
		return 100
	}
	previous := make([]int, len(b)+1)
	for j := range previous {
		previous[j] = j
	}
	current := make([]int, len(b)+1)
	for i := 1; i <= len(a); i++ {
		current[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			current[j] = min(previous[j]+1, current[j-1]+1, previous[j-1]+cost)
		}
		previous, current = current, previous
	}
	return (long - previous[len(b)]) * 100 / long
}

// excerptMarker は、フィードが記事の一部だけを載せるときに末尾に付ける「続きあり」の印。
// WordPress の既定は " [&hellip;]" で、&#8230; と書くサイトもある。postText は
// removeNonTextContent で文字参照を戻した後に消すので、どちらも […] として見つかる。
var excerptMarker = regexp.MustCompile(`\s*\[…\]\s*$`)

// codeMarker はサイトの CMS が銘柄リンクに置き換えるための目印（%%%184A%%%）。
// ザイ・オンラインのフィードは、記事ページでは銘柄ページへのリンクになるこの目印を、
// 展開しないまま description に載せている。中身のコードだけを残す。
var codeMarker = regexp.MustCompile(`%%%([0-9A-Za-z]+)%%%`)

// postText は項目の HTML を投稿の本文にする。画像は添付の末尾に 1 枚だけ出すので、本文から
// メディアを取り除く。「続きあり」の印と周りの空白はその後に消すので、メディアしか無い要約は
// 空になる。max に収まる本文は Markdown にして書式を残し、長い本文はプレーンテキストで切る。
// 書式の途中で切ると、壊れた記法が見えるため。max が 0 以下なら切らない。
func postText(body string, max int) (string, error) {
	body = codeMarker.ReplaceAllString(body, "$1")
	body = strings.TrimSpace(excerptMarker.ReplaceAllString(removeNonTextContent(body), ""))
	plain := plainText(body)
	if max <= 0 || utf8.RuneCountInString(plain) <= max {
		return html2md.ConvertString(body)
	}
	return escapeMarkdown(truncateText(plain, max)), nil
}

// postTitle はタイトルを max 文字に縮める。max が 0 以下なら縮めない。
func postTitle(title string, max int) string {
	if max <= 0 {
		return title
	}
	return truncateText(title, max)
}

// removeNonTextContent は、Markdown にする前の HTML から画像・動画・埋め込みを取り除く。
// 中身がメディアだけだったリンクも、空のリンクとして残らないよう取り除く。
func removeNonTextContent(body string) string {
	context := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(body), context)
	if err != nil {
		return body
	}
	root := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	for _, node := range nodes {
		root.AppendChild(node)
	}
	var clean func(*html.Node)
	clean = func(parent *html.Node) {
		for node := parent.FirstChild; node != nil; {
			next := node.NextSibling
			if node.Type == html.ElementNode && isNonTextContent(node.Data) {
				parent.RemoveChild(node)
			} else {
				clean(node)
				if node.Type == html.ElementNode && node.Data == "a" && !hasText(node) {
					parent.RemoveChild(node)
				}
			}
			node = next
		}
	}
	clean(root)
	var result strings.Builder
	for node := root.FirstChild; node != nil; node = node.NextSibling {
		if err := html.Render(&result, node); err != nil {
			return body
		}
	}
	return result.String()
}

func isNonTextContent(tag string) bool {
	switch tag {
	case "img", "picture", "source", "video", "audio", "iframe", "object", "embed", "svg", "canvas":
		return true
	default:
		return false
	}
}

func hasText(node *html.Node) bool {
	if node.Type == html.TextNode && strings.TrimSpace(node.Data) != "" {
		return true
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if hasText(child) {
			return true
		}
	}
	return false
}

// blockElements は行を終える要素。前後の文と続けて読まれないよう、空白をはさむ。
var blockElements = map[string]bool{
	"br": true, "p": true, "div": true, "li": true, "tr": true, "td": true, "th": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"blockquote": true, "pre": true, "hr": true, "dt": true, "dd": true,
}

// plainText は HTML の文字だけを、空白を 1 つにまとめて返す。
func plainText(body string) string {
	var b strings.Builder
	tokenizer := html.NewTokenizer(strings.NewReader(body))
	skip := 0
	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			return strings.Join(strings.Fields(b.String()), " ")
		case html.TextToken:
			if skip == 0 {
				b.Write(tokenizer.Text())
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := tokenizer.TagName()
			switch tag := string(name); {
			case tag == "script" || tag == "style":
				skip++
			case blockElements[tag]:
				b.WriteByte(' ')
			}
		case html.EndTagToken:
			name, _ := tokenizer.TagName()
			switch tag := string(name); {
			case (tag == "script" || tag == "style") && skip > 0:
				skip--
			case blockElements[tag]:
				b.WriteByte(' ')
			}
		}
	}
}

// truncateText は文を max 文字に縮め、切ったことを … で示す。末尾の近く（max の 3 分の 2 より
// 後ろ）に空白があれば、単語の途中で切らないようそこで切る。
func truncateText(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	end := max
	if space := strings.LastIndexFunc(string(runes[:max+1]), unicode.IsSpace); space >= 0 {
		if at := utf8.RuneCountInString(string(runes[:max+1])[:space]); at > max*2/3 {
			end = at
		}
	}
	return strings.TrimRightFunc(string(runes[:end]), unicode.IsSpace) + "…"
}

// markdownSpecial は、Markdown が記法として読みうる文字で、バックスラッシュを前に置けば
// どのクライアントも文字そのものとして読むもの。
const markdownSpecial = "`*_{}[]()#+-.!|>~"

// markdownEntities は、バックスラッシュではなく文字参照にする文字。Web クライアントの
// Markdown（Mattermost による marked のフォーク）は、< の前や、英数字が続く \ の前の
// バックスラッシュをエスケープと見なさず、バックスラッシュが見えてしまう（"\<4396>"）。
// & も文字参照にして、"&lt;" のような文をそのまま見せる。
var markdownEntities = map[rune]string{
	'\\': "&#92;",
	'<':  "&#60;",
	'&':  "&#38;",
}

// escapeMarkdown は、プレーンテキストが Markdown として読まれてもそのまま見えるようにする。
func escapeMarkdown(text string) string {
	var b strings.Builder
	for _, r := range text {
		if entity, ok := markdownEntities[r]; ok {
			b.WriteString(entity)
			continue
		}
		if strings.ContainsRune(markdownSpecial, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// attachmentEntities は Markdown が記法として読む文字を HTML 数値エンティティにする。
// attachment の title と author name はクライアントがエスケープせず Markdown
// （**[title](title_link)** など）に組み立てて描画するため、角かっこなどの文字があると
// リンク表記が壊れて生表記になる。エンティティは Markdown パーサーが描画時にデコードし、
// 壊れないまま元の文字として表示される。
var attachmentEntities = strings.NewReplacer(
	`\`, `&#92;`,
	`&`, `&#38;`,
	`<`, `&#60;`,
	`>`, `&#62;`,
	`[`, `&#91;`,
	`]`, `&#93;`,
	`*`, `&#42;`,
	`_`, `&#95;`,
	"`", `&#96;`,
	`~`, `&#126;`,
)

// encodeAttachmentText は attachment のフィールドを、Markdown として読んでも壊れず元の
// 文字として見える形にする。escapeMarkdown と違いバックスラッシュを使わないのは、title を
// プレーンテキストとして描画するクライアントではバックスラッシュ自身が見えてしまうため。
// エンティティは Markdown パーサーとプレーンテキスト描画時のデコード（Web の
// decodeHtmlEntities）の両方で元の文字に戻る。
func encodeAttachmentText(text string) string {
	return attachmentEntities.Replace(text)
}
