package config

import (
	"errors"
	"math"
	"net/url"
	"strconv"
	"strings"
)

// Tracing holds OpenTelemetry OTLP trace exporter settings, read from the
// standard OTEL_* environment variables. The exporter reads its remaining
// transport variables, such as OTEL_EXPORTER_OTLP_TIMEOUT, directly from the
// process environment.
type Tracing struct {
	// Endpoint is the full OTLP HTTP URL for exporting traces, or an empty
	// string to disable trace export. Laravel reads
	// OTEL_EXPORTER_OTLP_TRACES_ENDPOINT first, then falls back to
	// OTEL_EXPORTER_OTLP_ENDPOINT with /v1/traces appended. Endpoint is empty
	// when OTEL_SDK_DISABLED is true or OTEL_TRACES_EXPORTER is none.
	Endpoint string
	// Headers holds HTTP headers sent with every trace export, such as API
	// keys, merged from OTEL_EXPORTER_OTLP_HEADERS and then
	// OTEL_EXPORTER_OTLP_TRACES_HEADERS (for example,
	// x-api-key=secret,x-team=storefront).
	Headers map[string]string
	// ServiceName names the service under which traces are exported, read from
	// OTEL_SERVICE_NAME. When empty, Laravel uses service.name from
	// [Tracing.ResourceAttributes], or [App.Name] if that is also unset.
	ServiceName string
	// ResourceAttributes holds key-value pairs describing the service, read
	// from OTEL_RESOURCE_ATTRIBUTES, such as
	// deployment.environment.name=production.
	ResourceAttributes map[string]string
	// Sampler selects the trace sampling strategy, read from
	// OTEL_TRACES_SAMPLER: always_on, always_off, traceidratio,
	// parentbased_always_on (the default), parentbased_always_off, or
	// parentbased_traceidratio.
	Sampler string
	// SamplerRatio sets the fraction of traces kept by the traceidratio
	// samplers, read from OTEL_TRACES_SAMPLER_ARG. A value of 1 keeps every
	// trace, and 0.1 keeps one in ten.
	SamplerRatio float64
}

func tracingFromEnv(env *Env) Tracing {
	headers := env.Value("OTEL_EXPORTER_OTLP_HEADERS", nil, parseKeyValues)
	for name, value := range env.Value("OTEL_EXPORTER_OTLP_TRACES_HEADERS", nil, parseKeyValues) {
		if headers == nil {
			headers = map[string]string{}
		}
		headers[name] = value
	}

	return Tracing{
		Endpoint:           tracesEndpoint(env),
		Headers:            headers,
		ServiceName:        env.String("OTEL_SERVICE_NAME", ""),
		ResourceAttributes: env.Value("OTEL_RESOURCE_ATTRIBUTES", nil, parseKeyValues),
		Sampler:            env.Value("OTEL_TRACES_SAMPLER", "parentbased_always_on", parseSampler),
		SamplerRatio:       env.Value("OTEL_TRACES_SAMPLER_ARG", 1.0, parseRatio),
	}
}

func tracesEndpoint(env *Env) string {
	if env.Bool("OTEL_SDK_DISABLED", false) || strings.EqualFold(env.String("OTEL_TRACES_EXPORTER", "otlp"), "none") {
		return ""
	}
	if endpoint := env.Value("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "", parseEndpoint); endpoint != "" {
		return endpoint
	}
	if base := env.Value("OTEL_EXPORTER_OTLP_ENDPOINT", "", parseEndpoint); base != "" {
		return strings.TrimRight(base, "/") + "/v1/traces"
	}

	return ""
}

func parseEndpoint(value string) (string, error) {
	u, err := url.Parse(value)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("isn't an http or https URL, such as http://localhost:4318")
	}

	return value, nil
}

// parseKeyValues reads OpenTelemetry's lists of percent-encoded pairs, such
// as x-api-key=secret,x-team=storefront.
func parseKeyValues(value string) (map[string]string, error) {
	pairs := map[string]string{}
	for pair := range strings.SplitSeq(value, ",") {
		if strings.TrimSpace(pair) == "" {
			continue
		}
		key, raw, ok := strings.Cut(pair, "=")
		decoded, err := url.PathUnescape(strings.TrimSpace(raw))
		if key = strings.TrimSpace(key); !ok || key == "" || err != nil {
			return nil, errors.New("isn't a list of key=value pairs, such as x-api-key=secret")
		}
		pairs[key] = decoded
	}

	return pairs, nil
}

func parseSampler(value string) (string, error) {
	switch sampler := strings.ToLower(value); sampler {
	case "always_on", "always_off", "traceidratio", "parentbased_always_on", "parentbased_always_off", "parentbased_traceidratio":
		return sampler, nil
	}

	return "", errors.New("isn't a sampler: always_on, always_off, traceidratio, parentbased_always_on, parentbased_always_off, or parentbased_traceidratio")
}

func parseRatio(value string) (float64, error) {
	ratio, err := strconv.ParseFloat(value, 64)
	// NaN compares false with everything, so it's refused by name.
	if err != nil || math.IsNaN(ratio) || ratio < 0 || ratio > 1 {
		return 0, errors.New("isn't a number from 0 to 1")
	}

	return ratio, nil
}
