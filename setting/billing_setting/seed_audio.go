package billing_setting

import (
	"errors"
	"math"
	"slices"

	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/jsplugin"

	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/parser"
)

const (
	SeedAudioModel     = "doubao-seed-audio-1-5-261128"
	SeedGeneration     = "generation"
	SeedVideoReference = "video_reference"
	SeedDubbing        = "dubbing"
	SeedSeparation     = "separation"
	seedMaxSeconds     = 360
	SeedMaxTracks      = 6
)

var seedAudioKinds = []string{SeedGeneration, SeedVideoReference, SeedDubbing, SeedSeparation}

func SeedAudioMaxSeconds(kind string) int {
	if kind == SeedSeparation {
		return seedMaxSeconds * SeedMaxTracks
	}
	return seedMaxSeconds
}

func SeedAudioSchema() map[string]jsplugin.UsageFieldSchema {
	return map[string]jsplugin.UsageFieldSchema{
		"audio_type": {Enum: slices.Clone(seedAudioKinds),
			Description: jsplugin.LocalizedText{"en": "Audio task", "zh": "音频任务"},
			EnumLabels: map[string]jsplugin.LocalizedText{
				SeedGeneration:     {"en": "Audio generation", "zh": "音频生成"},
				SeedVideoReference: {"en": "Video reference", "zh": "视频参考"},
				SeedDubbing:        {"en": "Video dubbing", "zh": "视频翻配"},
				SeedSeparation:     {"en": "Audio separation", "zh": "音频分轨"},
			}},
		"seconds": {Type: "number", Unit: "second", MaxSeconds: SeedAudioMaxSeconds(SeedSeparation), Description: jsplugin.LocalizedText{"en": "Audio generation unit price", "zh": "音频生成单价"}},
	}
}

// Keep the price monotone over every millisecond, including between smoke
// vectors. Only the audio_type can select a row of the duration matrix.
func ValidateSeedAudioPrice(expression string) error {
	_, body := billingexpr.ParseExprVersion(expression)
	tree, err := parser.Parse(body)
	if err != nil {
		return err
	}
	invalid := errors.New("expected Seed Audio tiers with a non-negative seconds rate and optional per-request fee")
	node := tree.Node
	for {
		branch, ok := node.(*ast.ConditionalNode)
		if !ok {
			break
		}
		cond, ok := branch.Cond.(*ast.BinaryNode)
		if !ok || cond.Operator != "==" || cond.Left.String() != `u("audio_type")` {
			return invalid
		}
		kind, ok := cond.Right.(*ast.StringNode)
		if !ok || !slices.Contains(seedAudioKinds, kind.Value) || !validSeedAudioRate(branch.Exp1) {
			return invalid
		}
		node = branch.Exp2
	}
	if !validSeedAudioRate(node) {
		return invalid
	}
	return nil
}

func validSeedAudioRate(node ast.Node) bool {
	if call, ok := node.(*ast.CallNode); ok && call.Callee.String() == "tier" && len(call.Arguments) == 2 {
		if _, ok := call.Arguments[0].(*ast.StringNode); !ok {
			return false
		}
		node = call.Arguments[1]
	}
	if sum, ok := node.(*ast.BinaryNode); ok && sum.Operator == "+" {
		if !seedPriceLiteral(sum.Left) {
			return false
		}
		node = sum.Right
	}
	if div, ok := node.(*ast.BinaryNode); ok && div.Operator == "/" {
		if div.Right.String() != "60" {
			return false
		}
		node = div.Left
	}
	product, ok := node.(*ast.BinaryNode)
	return ok && product.Operator == "*" && product.Left.String() == `u("seconds")` && seedPriceLiteral(product.Right)
}

func seedPriceLiteral(n ast.Node) bool {
	switch v := n.(type) {
	case *ast.IntegerNode:
		return v.Value >= 0
	case *ast.FloatNode:
		return v.Value >= 0 && !math.IsInf(v.Value, 0)
	}
	return false
}
