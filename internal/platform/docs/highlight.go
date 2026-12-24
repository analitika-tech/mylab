package docs

import (
	"html"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/yuin/goldmark/util"
)

// highlight writes code, highlighted for lang with chroma: each token of a
// kind that has a color, in a span whose class names the kind, such as
// hl-keyword. The design system gives the classes its tokens' colors
// (docs/GUIDE.md), so both themes work. Code without a language, or of a
// language that chroma doesn't know, is plain.
func highlight(w util.BufWriter, lang, code string) {
	var lexer chroma.Lexer
	if lang != "" {
		lexer = lexers.Get(lang)
	}
	if lexer == nil {
		_, _ = w.WriteString(html.EscapeString(code))
		return
	}
	it, err := chroma.Coalesce(lexer).Tokenise(nil, code)
	if err != nil {
		_, _ = w.WriteString(html.EscapeString(code))
		return
	}
	for tok := it(); tok != chroma.EOF; tok = it() {
		class := tokenClass(tok.Type)
		if class == "" {
			_, _ = w.WriteString(html.EscapeString(tok.Value))
			continue
		}
		_, _ = w.WriteString(`<span class="` + class + `">` + html.EscapeString(tok.Value) + `</span>`)
	}
}

// tokenClass returns the class of a token of type t, or "" for one that has
// the text's color.
func tokenClass(t chroma.TokenType) string {
	switch {
	case t.InCategory(chroma.Comment):
		return "hl-comment"
	case t.InCategory(chroma.Keyword):
		return "hl-keyword"
	case t.InSubCategory(chroma.LiteralString):
		return "hl-string"
	case t.InSubCategory(chroma.LiteralNumber):
		return "hl-number"
	case t == chroma.GenericDeleted:
		return "hl-deleted"
	case t == chroma.GenericInserted:
		return "hl-inserted"
	case t == chroma.GenericHeading, t == chroma.GenericSubheading:
		return "hl-heading"
	case t == chroma.GenericPrompt:
		return "hl-prompt"
	}
	switch t {
	case chroma.NameFunction, chroma.NameFunctionMagic:
		return "hl-function"
	case chroma.NameBuiltin, chroma.NameBuiltinPseudo:
		return "hl-builtin"
	case chroma.NameTag:
		return "hl-tag"
	case chroma.NameAttribute:
		return "hl-attribute"
	case chroma.NameVariable, chroma.NameVariableClass, chroma.NameVariableGlobal, chroma.NameVariableInstance,
		chroma.NameVariableMagic:
		return "hl-variable"
	}
	return ""
}
