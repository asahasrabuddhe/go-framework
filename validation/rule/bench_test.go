package rule_test

import (
	"reflect"
	"testing"

	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

type benchItem struct {
	SKU      string `json:"sku"`
	Quantity int    `json:"quantity"`
}

func (i *benchItem) Rules() validation.Rules {
	return validation.For(i,
		rule.Field(&i.SKU, rule.Required, rule.Max(32)),
		rule.Field(&i.Quantity, rule.Required, rule.Min(1)),
	)
}

type benchOrder struct {
	Name     string      `json:"name"`
	Email    string      `json:"email"`
	Age      int         `json:"age"`
	Agree    bool        `json:"agree"`
	Delivery string      `json:"delivery"`
	Street   string      `json:"street"`
	Tags     []string    `json:"tags"`
	Items    []benchItem `json:"items"`
}

func (o *benchOrder) Rules() validation.Rules {
	return validation.For(o,
		rule.Field(&o.Name, rule.Required, rule.Max(255)),
		rule.Field(&o.Email, rule.Required, rule.Email),
		rule.Field(&o.Age, rule.Required, rule.Between(18, 120)),
		rule.Field(&o.Agree, rule.Accepted),
		rule.Field(&o.Delivery, rule.Required, rule.In("pickup", "post")),
		rule.Field(&o.Street, rule.When(o.Delivery == "post", rule.Required)),
		rule.Field(&o.Tags, rule.Max(5), rule.Each(rule.Required, rule.Max(20))),
		rule.Field(&o.Items, rule.Required, rule.Min(1)),
	)
}

func BenchmarkValidateNestedForm(b *testing.B) {
	data := map[string]any{
		"name":     "Taylor",
		"email":    "taylor@example.com",
		"age":      float64(30),
		"agree":    true,
		"delivery": "post",
		"street":   "1 Main St",
		"tags":     []any{"a", "b", "c"},
		"items": []any{
			map[string]any{"sku": "A1", "quantity": float64(1)},
			map[string]any{"sku": "B2", "quantity": float64(2)},
			map[string]any{"sku": "C3", "quantity": float64(3)},
		},
	}
	target := bindTestTarget(reflect.TypeFor[benchOrder](), data)

	for b.Loop() {
		errs, err := validation.Validator{}.Validate(b.Context(), validation.Input{Data: data, Target: target})
		if err != nil {
			b.Fatal(err)
		}
		if len(errs) > 0 {
			b.Fatal(errs)
		}
	}
}
