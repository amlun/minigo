package validator

import "testing"

func TestIsIP(t *testing.T) {
	for _, tt := range []struct {
		input string
		want  bool
	}{
		{"127.0.0.1", true}, {"0.0.0.0", true}, {"255.255.255.255", true},
		{"2001:db8::1", true}, {"::1", true}, {"::ffff:192.0.2.1", true},
		{"999.999.999.999", false}, {"256.1.1.1", false}, {"1.2.3", false},
		{"1.2.3.4:80", false}, {"127.0.0.1\n", false}, {"", false},
	} {
		if got := IsIP(tt.input); got != tt.want {
			t.Errorf("IsIP(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}

func TestPasswordLengthCountsCharacters(t *testing.T) {
	for _, tt := range []struct {
		password string
		want     bool
	}{
		{"Abcdefg1", true}, {"Abcdef1", false},
		{"Aa1汉汉", false}, {"Aa1汉汉汉汉汉", true},
	} {
		if got := IsStrongPassword(tt.password); got != tt.want {
			t.Errorf("IsStrongPassword(%q) = %v, want %v", tt.password, got, tt.want)
		}
		if got := ValidatePassword(tt.password, 8, true, true, true, false); got != tt.want {
			t.Errorf("ValidatePassword(%q) = %v, want %v", tt.password, got, tt.want)
		}
	}
}

func BenchmarkIsIP(b *testing.B) {
	for _, input := range []string{"192.168.100.200", "999.999.999.999", "2001:db8::1"} {
		b.Run(input+"/legacy-regexp", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				IPRegex.MatchString(input)
			}
		})
		b.Run(input+"/parse-ip", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				IsIP(input)
			}
		})
	}
}
