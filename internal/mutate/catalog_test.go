package mutate

import (
	"reflect"
	"slices"
	"testing"

	"ffuuzz/internal/model"
)

// Published defaults and actual pipeline defaults must describe the same selection.
func TestCatalogDefaultsMatchPipeline(t *testing.T) {
	pipeline := NewPipeline(model.MutationConfig{}, PipelineResources{})
	actual := map[string][]string{
		"uri": pipeline.uri.EnabledOps, "header": pipeline.header.EnabledOps,
		"json": pipeline.jsonM.EnabledOps, "param": pipeline.param.EnabledOps,
		"primitive": pipeline.primitive.EnabledOps, "xml": pipeline.xmlM.EnabledOps,
		"multipart": pipeline.multipartM.EnabledOps, "auth": pipeline.authM.EnabledOps,
		"cors": pipeline.corsM.EnabledOps, "encoding": pipeline.encodingM.EnabledOps,
		"graphql": pipeline.graphqlM.EnabledOps, "grammar": pipeline.grammarM.EnabledOps,
	}
	for _, category := range OperatorCategories() {
		if operators, exists := actual[category.ID]; exists && !reflect.DeepEqual(operators, category.Defaults) {
			t.Errorf("%s defaults disagree: runtime=%v catalog=%v", category.ID, operators, category.Defaults)
		}
	}
}

// Enabling one malformed family must not enable a different family's wire probes.
func TestRestrictedOperatorDefaultsFollowTheirOwnPermission(t *testing.T) {
	for _, family := range []string{"header", "json", "multipart", "encoding", "grammar"} {
		t.Run(family, func(t *testing.T) {
			features := operatorFeatures{}
			switch family {
			case "header":
				features.malformedHeaders = true
			case "json":
				features.malformedJSON = true
			case "multipart":
				features.malformedMultipart = true
			case "encoding":
				features.malformedEncoding = true
			case "grammar":
				features.customGrammar = true
			}
			for _, category := range OperatorCategories() {
				defaults := defaultOperators(category.ID, features)
				if category.ID != family && !reflect.DeepEqual(defaults, category.Defaults) {
					t.Fatal("permission enabled another family's operators", category.ID, defaults)
				}
				if category.ID == family && len(defaults) <= len(category.Defaults) {
					t.Fatal("explicit permission did not enable restricted operators", defaults)
				}
			}
		})
	}
}

// Exposing metadata must not let a consumer change later validation or defaults.
func TestOperatorCatalogReturnsOwnedMetadata(t *testing.T) {
	want := OperatorCategories()
	changed := OperatorCategories()
	for i := range changed {
		changed[i].Defaults[0] = "corrupted"
		changed[i].Operators[0].Name = "corrupted"
		for j := range changed[i].Operators {
			if len(changed[i].Operators[j].Requires) > 0 {
				changed[i].Operators[j].Requires[0] = "corrupted"
			}
		}
	}
	names := OperatorCatalog()
	for _, ops := range names {
		ops[0] = "corrupted"
	}
	if got := OperatorCategories(); !reflect.DeepEqual(got, want) {
		t.Fatal("returned catalog aliases internal policy")
	}
	for category, ops := range OperatorCatalog() {
		if slices.Contains(ops, "corrupted") {
			t.Fatal("returned name catalog aliases internal policy", category)
		}
	}
}
