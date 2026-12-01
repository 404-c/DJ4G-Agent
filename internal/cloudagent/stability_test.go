package cloudagent

import "testing"

func TestAgentMemoryLimitFromEnvironment(t *testing.T) {
	tests := []struct {
		value string
		want  int64
	}{
		{"", defaultAgentMemoryLimitBytes},
		{"64", 64 << 20},
		{" 128 ", 128 << 20},
		{"8", 8 << 20},
		{"4096", 4096 << 20},
		{"0", defaultAgentMemoryLimitBytes},
		{"4", defaultAgentMemoryLimitBytes},
		{"4097", defaultAgentMemoryLimitBytes},
		{"-64", defaultAgentMemoryLimitBytes},
		{"64MB", defaultAgentMemoryLimitBytes},
	}
	for _, test := range tests {
		t.Run(test.value, func(t *testing.T) {
			got := agentMemoryLimitFromEnvironment(func(key string) string {
				if key == "AIRSIM_MEMORY_LIMIT_MB" {
					return test.value
				}
				return ""
			})
			if got != test.want {
				t.Fatalf("AIRSIM_MEMORY_LIMIT_MB=%q 时上限=%d，期望 %d", test.value, got, test.want)
			}
		})
	}
}

func TestDefaultAgentMemoryLimitCoversIntegratedProcess(t *testing.T) {
	if defaultAgentMemoryLimitBytes != 64<<20 {
		t.Fatalf("集成版默认内存上限应为 64MB，实际 %d", defaultAgentMemoryLimitBytes)
	}
	if agentGCPercent != 50 {
		t.Fatalf("GC 百分比应保持 50，实际 %d", agentGCPercent)
	}
}
