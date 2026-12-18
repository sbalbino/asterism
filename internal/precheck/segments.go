package precheck

import "strings"

// Segment é um pedaço do corpo de uma mensagem: texto comum, trecho marcado
// por Marks ou caractere invisível (já escrito como "␣U+200B").
type Segment struct {
	Text              string
	Marked, Invisible bool
}

// Segments corta body nos trechos de Marks. O texto volta sem "\r" e a
// concatenação dos segmentos comuns e marcados é o corpo inteiro; só o
// caractere invisível troca de forma, para a pessoa poder vê-lo.
func Segments(body string) []Segment {
	body = strings.ReplaceAll(body, "\r", "")
	var out []Segment
	pos := 0
	for _, sp := range Marks(body) {
		if sp.Start > pos {
			out = append(out, Segment{Text: body[pos:sp.Start]})
		}
		if sp.Invisible {
			r := []rune(body[sp.Start:sp.End])[0]
			out = append(out, Segment{Text: invisibleText(r), Marked: true, Invisible: true})
		} else {
			out = append(out, Segment{Text: body[sp.Start:sp.End], Marked: true})
		}
		pos = sp.End
	}
	if pos < len(body) {
		out = append(out, Segment{Text: body[pos:]})
	}
	return out
}
