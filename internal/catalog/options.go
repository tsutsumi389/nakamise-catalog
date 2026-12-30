package catalog

import (
	"encoding/json"
	"fmt"
	"strings"

	catalogv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/catalog/v1"
)

const (
	maxOptions    = 10
	maxChoices    = 20
	maxTextLength = 200
	maxExtraYen   = 1_000_000
)

// option は、選択肢をDBに保存する形。choices があれば選ぶもの、なければ文字を入力するもの。
type option struct {
	Name      string   `json:"name"`
	Required  bool     `json:"required,omitempty"`
	Choices   []choice `json:"choices,omitempty"`
	MaxLength int32    `json:"max_length,omitempty"`
	ExtraYen  int64    `json:"extra_yen,omitempty"`
	Note      string   `json:"note,omitempty"`
}

type choice struct {
	Name     string `json:"name"`
	ExtraYen int64  `json:"extra_yen,omitempty"`
}

// readOptions は、選択肢を確かめて、保存する形にする。
func readOptions(in []*catalogv1.ProductOption) ([]byte, error) {
	if len(in) > maxOptions {
		return nil, invalid("選択肢は10種類までです")
	}
	res, names := make([]option, len(in)), map[string]bool{}
	for i, o := range in {
		r := option{Name: strings.TrimSpace(o.GetName()), Required: o.GetRequired(), Note: strings.TrimSpace(o.GetNote())}
		switch {
		case !lengthBetween(r.Name, 1, 50):
			return nil, invalid("選択肢の名前は1から50文字です")
		case names[r.Name]:
			return nil, invalid("選択肢の名前が重複しています")
		case !lengthBetween(r.Note, 0, 200):
			return nil, invalid("選択肢の案内は200文字までです")
		}
		names[r.Name] = true
		switch o.GetKind() {
		case catalogv1.OptionKind_OPTION_KIND_CHOICE:
			if n := len(o.GetChoices()); n < 1 || n > maxChoices {
				return nil, invalid("選べるものは1から20個です")
			}
			seen := map[string]bool{}
			for _, c := range o.GetChoices() {
				name := strings.TrimSpace(c.GetName())
				switch {
				case !lengthBetween(name, 1, 50):
					return nil, invalid("選べるものの名前は1から50文字です")
				case seen[name]:
					return nil, invalid("選べるものの名前が重複しています")
				case !validExtra(c.GetExtraYen()):
					return nil, invalid("追加の料金は0円から100万円です")
				}
				seen[name] = true
				r.Choices = append(r.Choices, choice{Name: name, ExtraYen: c.GetExtraYen()})
			}
		case catalogv1.OptionKind_OPTION_KIND_TEXT:
			if o.GetMaxLength() < 1 || o.GetMaxLength() > maxTextLength {
				return nil, invalid("入力できる文字数は1から200文字です")
			}
			if !validExtra(o.GetExtraYen()) {
				return nil, invalid("追加の料金は0円から100万円です")
			}
			r.MaxLength, r.ExtraYen = o.GetMaxLength(), o.GetExtraYen()
		default:
			return nil, invalid("選択肢の種類が必要です")
		}
		res[i] = r
	}
	return json.Marshal(res)
}

func validExtra(yen int64) bool { return yen >= 0 && yen <= maxExtraYen }

// toOptions は、このサービスが確かめて保存した選択肢を、APIの形にする。
func toOptions(b []byte) []*catalogv1.ProductOption {
	var list []option
	if err := json.Unmarshal(b, &list); err != nil {
		panic(fmt.Errorf("products の選択肢の JSON が壊れています: %w", err))
	}
	res := make([]*catalogv1.ProductOption, len(list))
	for i, o := range list {
		res[i] = &catalogv1.ProductOption{
			Name: o.Name, Required: o.Required, MaxLength: o.MaxLength, ExtraYen: o.ExtraYen, Note: o.Note, Kind: catalogv1.OptionKind_OPTION_KIND_TEXT,
		}
		if len(o.Choices) > 0 {
			res[i].Kind = catalogv1.OptionKind_OPTION_KIND_CHOICE
		}
		for _, c := range o.Choices {
			res[i].Choices = append(res[i].Choices, &catalogv1.OptionChoice{Name: c.Name, ExtraYen: c.ExtraYen})
		}
	}
	return res
}
