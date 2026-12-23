package livetrade

import (
	"strings"
	"sync"

	"github.com/dyike/CortexGo/internal/market"
)

var dynamicSymbolNames sync.Map // canonical symbol -> display name

// RegisterSymbolName caches a stock's localized name (e.g. from Longbridge StaticInfo or marketSvc).
func RegisterSymbolName(symbol, name string) {
	canon, _ := market.NormalizeSymbol(symbol)
	name = strings.TrimSpace(name)
	if canon == "" || name == "" {
		return
	}
	dynamicSymbolNames.Store(canon, name)
}

// LookupSymbolName returns the Chinese/common display name for a canonical HK or US symbol,
// checking dynamically fetched exchange metadata first, then the built-in fast dictionary.
func LookupSymbolName(symbol string) string {
	canon, _ := market.NormalizeSymbol(symbol)
	if canon == "" {
		return ""
	}
	if v, ok := dynamicSymbolNames.Load(canon); ok {
		if s, ok2 := v.(string); ok2 && s != "" {
			return s
		}
	}
	if name, ok := builtinSymbolNames[canon]; ok {
		return name
	}
	return ""
}

// ShortSymbolName returns a compact 2-5 char name for tight pill chips (e.g. "腾讯", "美团", "恒科ETF").
func ShortSymbolName(symbol string) string {
	canon, _ := market.NormalizeSymbol(symbol)
	if canon == "" {
		return ""
	}
	if s, ok := shortSymbolNames[canon]; ok {
		return s
	}
	full := LookupSymbolName(canon)
	if full == "" {
		return ""
	}
	full = strings.TrimSuffix(full, "-SW")
	full = strings.TrimSuffix(full, "-W")
	full = strings.TrimSuffix(full, "-S")
	full = strings.TrimSuffix(full, "股份")
	full = strings.TrimSuffix(full, "集团")
	full = strings.TrimSuffix(full, "控股")
	r := []rune(full)
	if len(r) > 4 {
		return string(r[:4])
	}
	return full
}

var shortSymbolNames = map[string]string{
	"hk00700": "腾讯",
	"hk09988": "阿里",
	"hk03690": "美团",
	"hk01810": "小米",
	"hk09618": "京东",
	"hk01211": "比亚迪",
	"hk00981": "中芯",
	"hk09999": "网易",
	"hk09888": "百度",
	"hk01024": "快手",
	"hk02015": "理想",
	"hk09866": "蔚来",
	"hk09868": "小鹏",
	"hk01347": "华虹",
	"hk00992": "联想",
	"hk00285": "比电",
	"hk02318": "平安",
	"hk01299": "友邦",
	"hk00388": "港交所",
	"hk00939": "建行",
	"hk01398": "工行",
	"hk00941": "中移动",
	"hk00883": "中海油",
	"hk00857": "中石油",
	"hk01088": "神华",
	"hk02800": "盈富",
	"hk03033": "恒科ETF",
	"hk03067": "安硕恒科",
	"hk07226": "2x多恒科",
	"hk07552": "2x空恒科",
	"hk07200": "2x多恒指",
	"hk07500": "2x空恒指",
}

var builtinSymbolNames = map[string]string{
	// HKEX Core Tech, Auto, Semis, Financials, Energy & ETFs
	"hk00700": "腾讯控股",
	"hk09988": "阿里巴巴-W",
	"hk03690": "美团-W",
	"hk01810": "小米集团-W",
	"hk09618": "京东集团-SW",
	"hk09888": "百度集团-SW",
	"hk01024": "快手-W",
	"hk09999": "网易-S",
	"hk01211": "比亚迪股份",
	"hk02015": "理想汽车-W",
	"hk09866": "蔚来-SW",
	"hk09868": "小鹏汽车-W",
	"hk00175": "吉利汽车",
	"hk00981": "中芯国际",
	"hk01347": "华虹半导体",
	"hk00992": "联想集团",
	"hk00285": "比亚迪电子",
	"hk02382": "舜宇光学科技",
	"hk02269": "药明生物",
	"hk01177": "中国生物制药",
	"hk02318": "中国平安",
	"hk01299": "友邦保险",
	"hk00388": "香港交易所",
	"hk00939": "建设银行",
	"hk01398": "工商银行",
	"hk03988": "中国银行",
	"hk00005": "汇丰控股",
	"hk00941": "中国移动",
	"hk00883": "中国海洋石油",
	"hk00857": "中国石油股份",
	"hk00386": "中国石油化工",
	"hk01088": "中国神华",
	"hk02899": "紫金矿业",
	"hk02800": "盈富基金",
	"hk02828": "恒生中国企业",
	"hk03033": "南方恒生科技",
	"hk03067": "安硕恒生科技",
	"hk03032": "恒生科技ETF",
	"hk03110": "GX恒生高股息",
	"hk07226": "南方两倍看多恒科",
	"hk07552": "南方两倍看空恒科",
	"hk07200": "南方两倍看多恒指",
	"hk07500": "南方两倍看空恒指",

	// US Mega-cap, Semis, Growth, Energy, Macro & Hedge ETFs
	"usNVDA":  "英伟达",
	"usAAPL":  "苹果",
	"usTSLA":  "特斯拉",
	"usMSFT":  "微软",
	"usMETA":  "Meta",
	"usAMZN":  "亚马逊",
	"usAMD":   "AMD",
	"usPLTR":  "Palantir",
	"usGOOGL": "谷歌-A",
	"usGOOG":  "谷歌-C",
	"usAVGO":  "博通",
	"usMU":    "美光科技",
	"usTSM":   "台积电",
	"usARM":   "Arm",
	"usMRVL":  "迈威尔科技",
	"usANET":  "Arista网络",
	"usVRT":   "维谛技术",
	"usORCL":  "甲骨文",
	"usNFLX":  "奈飞",
	"usCRWD":  "CrowdStrike",
	"usPANW":  "Palo Alto",
	"usUBER":  "优步",
	"usSPOT":  "Spotify",
	"usAPP":   "AppLovin",
	"usCOIN":  "Coinbase",
	"usMSTR":  "Strategy",
	"usHOOD":  "Robinhood",
	"usRKLB":  "Rocket Lab",
	"usSMCI":  "超微电脑",
	"usLLY":   "礼来",
	"usJPM":   "摩根大通",
	"usGS":    "高盛",
	"usXOM":   "埃克森美孚",
	"usCVX":   "雪佛龙",
	"usGE":    "GE航空",
	"usCAT":   "卡特彼勒",
	"usBABA":  "阿里巴巴",
	"usPDD":   "拼多多",
	"usQQQ":   "纳指100 ETF",
	"usSPY":   "标普500 ETF",
	"usIWM":   "罗素2000 ETF",
	"usSMH":   "半导体 ETF",
	"usXLE":   "能源板块 ETF",
	"usXLF":   "金融板块 ETF",
	"usGLD":   "黄金 ETF",
	"usSLV":   "白银 ETF",
	"usTLT":   "20年美债 ETF",
	"usIBIT":  "比特币 ETF",
	"usPSQ":   "做空纳指 ETF",
	"usSQQQ":  "三倍做空纳指",
	"usTQQQ":  "三倍做多纳指",
}
