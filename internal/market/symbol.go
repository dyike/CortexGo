package market

import (
	"strings"
	"unicode"
)

// NormalizeSymbol converts user/API symbol formats into canonical internal form:
//   - A-share / CN ETF: "sh600519", "sz300750", "bj430047"
//   - HK: "hk00700", "hkHSI"
//   - US: "usNVDA", "usIXIC"
func NormalizeSymbol(raw string) (symbol string, mkt string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", MarketCN
	}
	lower := strings.ToLower(s)

	// Already canonical prefixes
	if strings.HasPrefix(lower, "sh") || strings.HasPrefix(lower, "sz") || strings.HasPrefix(lower, "bj") {
		prefix := lower[:2]
		code := s[2:]
		return prefix + code, classifyCNMarket(prefix, code)
	}
	if strings.HasPrefix(lower, "hk") {
		code := strings.ToUpper(s[2:])
		if isDigits(code) && len(code) < 5 {
			code = strings.Repeat("0", 5-len(code)) + code
		}
		return "hk" + code, MarketHK
	}
	if strings.HasPrefix(lower, "us") {
		code := strings.ToUpper(strings.TrimPrefix(s[2:], "."))
		return "us" + code, MarketUS
	}

	// Suffix formats: 600519.SH, 00700.HK, AAPL.US
	if idx := strings.LastIndex(s, "."); idx > 0 {
		code := s[:idx]
		suf := strings.ToUpper(s[idx+1:])
		switch suf {
		case "SH", "SS":
			return "sh" + code, classifyCNMarket("sh", code)
		case "SZ":
			return "sz" + code, classifyCNMarket("sz", code)
		case "BJ":
			return "bj" + code, MarketCN
		case "HK":
			if isDigits(code) && len(code) < 5 {
				code = strings.Repeat("0", 5-len(code)) + code
			}
			return "hk" + strings.ToUpper(code), MarketHK
		case "US", "O", "N":
			return "us" + strings.ToUpper(code), MarketUS
		}
	}

	// Bare 6-digit CN code
	if len(s) == 6 && isDigits(s) {
		switch {
		case strings.HasPrefix(s, "6"), strings.HasPrefix(s, "5"), strings.HasPrefix(s, "9"):
			return "sh" + s, classifyCNMarket("sh", s)
		case strings.HasPrefix(s, "0"), strings.HasPrefix(s, "1"), strings.HasPrefix(s, "2"), strings.HasPrefix(s, "3"):
			return "sz" + s, classifyCNMarket("sz", s)
		case strings.HasPrefix(s, "4"), strings.HasPrefix(s, "8"):
			return "bj" + s, MarketCN
		}
	}

	// Bare 5-digit HK code
	if len(s) == 5 && isDigits(s) {
		return "hk" + s, MarketHK
	}

	// Otherwise treat alphabetic tickers as US
	return "us" + strings.ToUpper(s), MarketUS
}

func classifyCNMarket(prefix, code string) string {
	if prefix == "sh" && (strings.HasPrefix(code, "51") || strings.HasPrefix(code, "56") || strings.HasPrefix(code, "58")) {
		return MarketETF
	}
	if prefix == "sz" && (strings.HasPrefix(code, "15") || strings.HasPrefix(code, "16")) {
		return MarketETF
	}
	return MarketCN
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// DisplayCode returns a human-friendly display ticker (e.g. "600519.SH", "00700.HK", "NVDA").
func DisplayCode(canonical string) string {
	lower := strings.ToLower(canonical)
	switch {
	case strings.HasPrefix(lower, "sh"):
		return canonical[2:] + ".SH"
	case strings.HasPrefix(lower, "sz"):
		return canonical[2:] + ".SZ"
	case strings.HasPrefix(lower, "bj"):
		return canonical[2:] + ".BJ"
	case strings.HasPrefix(lower, "hk"):
		return strings.ToUpper(canonical[2:]) + ".HK"
	case strings.HasPrefix(lower, "us"):
		return strings.ToUpper(canonical[2:])
	default:
		return canonical
	}
}

// ToEastMoneySecID maps a canonical symbol to EastMoney's secid parameter.
func ToEastMoneySecID(canonical string) string {
	lower := strings.ToLower(canonical)
	switch {
	case strings.HasPrefix(lower, "sh"):
		return "1." + canonical[2:]
	case strings.HasPrefix(lower, "sz"), strings.HasPrefix(lower, "bj"):
		return "0." + canonical[2:]
	case strings.HasPrefix(lower, "hk"):
		code := strings.ToUpper(canonical[2:])
		if code == "HSI" {
			return "100.HSI"
		}
		return "116." + code
	case strings.HasPrefix(lower, "us"):
		code := strings.ToUpper(canonical[2:])
		if code == "IXIC" {
			return "100.NDX"
		}
		return "105." + code
	default:
		return "1." + canonical
	}
}

// ToTencentCode maps a canonical symbol to Tencent qt.gtimg.cn / ifzq format.
func ToTencentCode(canonical string) string {
	lower := strings.ToLower(canonical)
	switch {
	case strings.HasPrefix(lower, "sh"), strings.HasPrefix(lower, "sz"), strings.HasPrefix(lower, "bj"):
		return lower
	case strings.HasPrefix(lower, "hk"):
		return "hk" + strings.ToUpper(canonical[2:])
	case strings.HasPrefix(lower, "us"):
		code := strings.ToUpper(canonical[2:])
		if code == "IXIC" {
			return "us.IXIC"
		}
		return "us" + code
	default:
		return canonical
	}
}
