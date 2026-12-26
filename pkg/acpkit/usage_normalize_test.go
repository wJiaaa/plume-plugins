// usage_normalize_test.go 验证 NormalizePromptUsage 对含缓存、不含缓存、含思考 Token 与缺省 totalTokens 的口径归一。
package acpkit

import "testing"

func TestNormalizePromptUsage(t *testing.T) {
	cases := []struct {
		name string
		in   *PromptUsage
		want NormalizedPromptUsage
	}{
		{
			name: "nil_usage",
			in:   nil,
			want: NormalizedPromptUsage{},
		},
		{
			name: "no_cache_passthrough",
			in:   &PromptUsage{InputTokens: 1200, OutputTokens: 300, TotalTokens: 1500},
			want: NormalizedPromptUsage{InputTokens: 1200, OutputTokens: 300, TotalTokens: 1500},
		},
		{
			name: "inclusive_input_strips_cache",
			in:   &PromptUsage{InputTokens: 10000, OutputTokens: 500, CachedReadTokens: 8000, CachedWriteTokens: 1000, TotalTokens: 10500},
			want: NormalizedPromptUsage{InputTokens: 1000, OutputTokens: 500, CacheReadTokens: 8000, CacheWriteTokens: 1000, TotalTokens: 10500},
		},
		{
			name: "exclusive_input_preserved",
			in:   &PromptUsage{InputTokens: 2000, OutputTokens: 500, CachedReadTokens: 8000, CachedWriteTokens: 1000, TotalTokens: 11500},
			want: NormalizedPromptUsage{InputTokens: 2000, OutputTokens: 500, CacheReadTokens: 8000, CacheWriteTokens: 1000, TotalTokens: 11500},
		},
		{
			name: "exclusive_with_thought_tokens",
			in:   &PromptUsage{InputTokens: 2000, OutputTokens: 500, ThoughtTokens: 300, CachedReadTokens: 8000, TotalTokens: 10800},
			want: NormalizedPromptUsage{InputTokens: 2000, OutputTokens: 500, CacheReadTokens: 8000, TotalTokens: 10800},
		},
		{
			name: "inclusive_with_separate_thought_tokens",
			in:   &PromptUsage{InputTokens: 10000, OutputTokens: 500, ThoughtTokens: 9000, CachedReadTokens: 8000, TotalTokens: 19500},
			want: NormalizedPromptUsage{InputTokens: 2000, OutputTokens: 500, CacheReadTokens: 8000, TotalTokens: 19500},
		},
		{
			name: "omitted_total_keeps_input_safely",
			in:   &PromptUsage{InputTokens: 500, OutputTokens: 200, CachedReadTokens: 8000, TotalTokens: 0},
			want: NormalizedPromptUsage{InputTokens: 500, OutputTokens: 200, CacheReadTokens: 8000, TotalTokens: 8700},
		},
		{
			name: "input_smaller_than_cache_never_zeroed",
			in:   &PromptUsage{InputTokens: 500, OutputTokens: 200, CachedReadTokens: 8000, TotalTokens: 1000},
			want: NormalizedPromptUsage{InputTokens: 500, OutputTokens: 200, CacheReadTokens: 8000, TotalTokens: 8700},
		},
		{
			name: "negative_values_clamped",
			in:   &PromptUsage{InputTokens: -5, OutputTokens: -2, CachedReadTokens: -1, CachedWriteTokens: -3, TotalTokens: -10},
			want: NormalizedPromptUsage{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizePromptUsage(tc.in)
			if got != tc.want {
				t.Fatalf("NormalizePromptUsage(%+v) = %+v, want %+v", tc.in, got, tc.want)
			}
		})
	}
}
