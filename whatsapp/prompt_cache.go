package whatsapp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"wa-server/ramstore"
)

// =============================================================================
// TOKEN CACHE + PROFESSIONAL MARKETING/SALES & VENDOR MANAGEMENT ENGINE (v4)
//
// Why this replaces the old Micro-Capsule approach:
//   1. 100% STATIC, BIT-FOR-BIT IDENTICAL SYSTEM PREFIX across every turn &
//      every customer — enabling REAL provider-side Prompt / Token Caching:
//        • Gemini Explicit Context Caching (v1beta/cachedContents, 45m TTL) +
//          Gemini Implicit Prefix Caching (75-90% input token discount)
//        • Groq & OpenAI Automatic Prefix Caching (50%+ discount on cached prefix)
//   2. ZERO prompt mangling — full, crystal-clear, natural Marketing & Sales
//      Agent SOP (for vendor_store) and WaMart Mall Vendor Growth Manager SOP
//      (for admin_vendor_manager) so every reply feels warm, human, and trustworthy.
//   3. Dynamic per-customer / per-vendor live state (Cart, Profile, Matched
//      Products, Matched Vendor record) is attached ONLY to the latest user
//      message — keeping the cached system prefix completely untouched.
//   4. Strict Anti-Gibberish Output Quality Guard + Safe Temperature Clamping
//      (0.20–0.45) + Literal \n Unescaping so corrupted multilingual outputs
//      NEVER reach WhatsApp customers.
// =============================================================================

// -----------------------------------------------------------------------------
// 1. PRODUCT SHORT-ID ALIASING (P1, P2... -> Exact RAM ProductID)
// -----------------------------------------------------------------------------

type ProductAliasMap struct {
	realToAlias map[string]string
	aliasToReal map[string]string
	nextNum     int
}

func NewProductAliasMap() *ProductAliasMap {
	return &ProductAliasMap{
		realToAlias: make(map[string]string, 24),
		aliasToReal: make(map[string]string, 24),
		nextNum:     1,
	}
}

func (m *ProductAliasMap) Register(realID string) string {
	realID = strings.TrimSpace(realID)
	if realID == "" {
		return ""
	}
	if m == nil {
		return realID
	}
	if alias, ok := m.realToAlias[realID]; ok {
		return alias
	}
	alias := fmt.Sprintf("P%d", m.nextNum)
	m.nextNum++
	m.realToAlias[realID] = alias
	m.aliasToReal[strings.ToLower(alias)] = realID
	m.aliasToReal[fmt.Sprintf("%d", m.nextNum-1)] = realID
	return alias
}

func (m *ProductAliasMap) Resolve(idOrAlias string) string {
	raw := strings.TrimSpace(idOrAlias)
	if raw == "" || m == nil {
		return raw
	}
	key := strings.ToLower(strings.TrimPrefix(raw, "#"))
	if realID, ok := m.aliasToReal[key]; ok {
		return realID
	}
	return raw
}

func (m *ProductAliasMap) Count() int {
	if m == nil {
		return 0
	}
	return len(m.realToAlias)
}

func ResolveActionProductAliases(resp *OctopusAIResponse, aliases *ProductAliasMap) {
	if resp == nil || aliases == nil || aliases.Count() == 0 {
		return
	}
	for i := range resp.Actions {
		p := resp.Actions[i].Payload
		if p == nil || len(p.CartItems) == 0 {
			continue
		}
		for j := range p.CartItems {
			p.CartItems[j].ID = aliases.Resolve(p.CartItems[j].ID)
		}
	}
	if resp.HandPayload != nil {
		for j := range resp.HandPayload.CartItems {
			resp.HandPayload.CartItems[j].ID = aliases.Resolve(resp.HandPayload.CartItems[j].ID)
		}
	}
	for j := range resp.CartItems {
		resp.CartItems[j].ProductID = aliases.Resolve(resp.CartItems[j].ProductID)
	}
}

// -----------------------------------------------------------------------------
// 2. SAFE TEMPERATURE & OUTPUT QUALITY / ANTI-GIBBERISH GUARD
// -----------------------------------------------------------------------------

// clampSalesTemperature locks sampling to [0.20, 0.35] (default 0.28) so
// gemini-3.5/3.1-flash-lite, gemma-4-26b/31b, and openai/gpt-oss-120b/20b produce
// crisp, natural Hinglish/English replies with zero multilingual drift.
func clampSalesTemperature(t float64) float64 {
	if t <= 0 {
		return 0.28
	}
	if t < 0.20 {
		return 0.20
	}
	if t > 0.35 {
		return 0.35
	}
	return t
}

var (
	gibberishHyphenChainRe = regexp.MustCompile(`(?i)\b[a-z]{2,12}(?:-[a-z]{2,12}){3,}\b`)
	rawEscapeGarbageRe     = regexp.MustCompile(`\\[a-zA-Z]{2,}:`)
)

// ValidateAIReplyQuality inspects an AI reply BEFORE delivering it to WhatsApp.
// Returns (true, "") when clean, or (false, reason) if corrupted/gibberish tokens
// are detected so the pool can automatically fail over to a clean model.
func ValidateAIReplyQuality(replyText string, configuredLanguage string) (bool, string) {
	s := strings.TrimSpace(replyText)
	if s == "" {
		return false, "empty reply"
	}

	langLow := strings.ToLower(strings.TrimSpace(configuredLanguage))
	allowArabic := strings.Contains(langLow, "urdu") || strings.Contains(langLow, "arab")

	var foreignScriptCount int
	var weirdDiacriticCount int
	var controlCharCount int
	var totalLetters int

	for _, r := range s {
		if r < 0x20 && r != '\n' && r != '\r' && r != '\t' {
			controlCharCount++
			continue
		}
		if unicode.IsLetter(r) {
			totalLetters++
			// Reject CJK (Chinese/Japanese/Korean), Cyrillic, Thai, Hangul, Greek
			if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Cyrillic, unicode.Thai, unicode.Greek, unicode.Georgian, unicode.Armenian) {
				foreignScriptCount++
				continue
			}
			if !allowArabic && unicode.In(r, unicode.Arabic, unicode.Hebrew) {
				foreignScriptCount++
				continue
			}
			// Flag unusual Latin Extended macrons/diacritics (e.g. "Swāgat", Vietnamese drift)
			if r >= 0x0100 && r <= 0x024F {
				weirdDiacriticCount++
			}
		}
	}

	if controlCharCount > 0 {
		return false, fmt.Sprintf("contains %d raw control chars", controlCharCount)
	}
	if foreignScriptCount > 0 {
		return false, fmt.Sprintf("contains %d unexpected foreign script characters (CJK/Cyrillic/etc)", foreignScriptCount)
	}
	if weirdDiacriticCount >= 3 || (totalLetters > 0 && weirdDiacriticCount*100/totalLetters >= 8) {
		return false, fmt.Sprintf("excessive Latin diacritic drift (%d chars)", weirdDiacriticCount)
	}
	if gibberishHyphenChainRe.MatchString(s) {
		return false, "detected hyphenated nonsense token chain"
	}
	if rawEscapeGarbageRe.MatchString(s) {
		return false, "detected corrupted backslash-escape token dump"
	}

	// Check for unrendered literal "\n" spam (more than 2 literal backslash-n after sanitization means malformed output)
	if strings.Count(s, `\n`) >= 3 {
		return false, "contains unescaped literal \\n sequences"
	}

	// Check for severe repetitive token loop (same 4+ char word repeated 5+ times consecutively)
	words := strings.Fields(strings.ToLower(s))
	if len(words) >= 8 {
		run := 1
		for i := 1; i < len(words); i++ {
			if len(words[i]) >= 4 && words[i] == words[i-1] {
				run++
				if run >= 4 {
					return false, "detected repetitive word degeneration loop"
				}
			} else {
				run = 1
			}
		}
	}

	return true, ""
}

// -----------------------------------------------------------------------------
// 3. STATIC CACHEABLE SYSTEM PROMPTS (100% IDENTICAL PREFIX FOR TOKEN CACHING)
// -----------------------------------------------------------------------------

type cachedStaticPromptEntry struct {
	fingerprint string
	prompt      string
	hash        string
	estTokens   int
	builtAt     time.Time
}

var (
	staticPromptMu        sync.RWMutex
	staticStorePromptMemo cachedStaticPromptEntry
	staticAdminPromptMemo cachedStaticPromptEntry
)

func sha256ShortHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:12])
}

func estimateTokenCount(s string) int {
	n := len([]rune(strings.TrimSpace(s)))
	if n == 0 {
		return 0
	}
	return (n*10 + 35) / 36
}

// buildStaticCatalogDirectory creates a deterministic, sorted category & top-sellers
// summary baked into the static system prompt (rebuilt ONLY when catalog changes).
func buildStaticCatalogDirectory(products []ramstore.Product) (string, string) {
	if len(products) == 0 {
		return "", ""
	}
	// Deterministic sort by category then name so the static prefix hash never jitters
	sorted := make([]ramstore.Product, len(products))
	copy(sorted, products)
	sort.Slice(sorted, func(i, j int) bool {
		ci := strings.ToLower(strings.TrimSpace(sorted[i].Category))
		cj := strings.ToLower(strings.TrimSpace(sorted[j].Category))
		if ci != cj {
			return ci < cj
		}
		return strings.ToLower(strings.TrimSpace(sorted[i].Name)) < strings.ToLower(strings.TrimSpace(sorted[j].Name))
	})

	catCounts := make(map[string]int)
	var catOrder []string
	var featured []string
	var fpBuilder strings.Builder

	for _, p := range sorted {
		cat := strings.TrimSpace(p.Category)
		if cat == "" {
			cat = "General"
		}
		if _, exists := catCounts[cat]; !exists {
			catOrder = append(catOrder, cat)
		}
		catCounts[cat]++
		fpBuilder.WriteString(p.ID)
		fpBuilder.WriteString("|")
		fpBuilder.WriteString(p.Name)
		fpBuilder.WriteString("|")
		fpBuilder.WriteString(formatRupeeCompact(p.EffectivePrice()))
		fpBuilder.WriteString(";")

		if len(featured) < 12 {
			featured = append(featured, fmt.Sprintf("%s (₹%s)", strings.TrimSpace(p.Name), formatRupeeCompact(p.EffectivePrice())))
		}
	}

	var dir strings.Builder
	var catParts []string
	for _, c := range catOrder {
		catParts = append(catParts, fmt.Sprintf("%s (%d)", c, catCounts[c]))
	}
	dir.WriteString("Available Categories: " + strings.Join(catParts, ", "))
	if len(featured) > 0 {
		dir.WriteString("\nPopular Store Highlights: " + strings.Join(featured, " | "))
	}
	return dir.String(), sha256ShortHex(fpBuilder.String())
}

// BuildStaticStoreSalesSystemPrompt returns a 100% static, bit-for-bit stable Marketing
// & Sales Agent system prompt for `vendor_store` mode. Zero per-customer fields ever
// enter this string, maximizing Gemini Explicit/Implicit & Groq/OpenAI Prefix Token Caching.
func BuildStaticStoreSalesSystemPrompt(cfg *UserConfigRAM) (prompt string, hash string, estTokens int) {
	bName := strings.TrimSpace(cfg.BusinessName)
	if bName == "" {
		bName = "Our Store"
	}
	bType := strings.TrimSpace(cfg.BusinessType)
	if bType == "" {
		bType = "Retail Store"
	}
	lang := strings.TrimSpace(cfg.Language)
	if lang == "" {
		lang = "Hinglish"
	}
	policies := strings.TrimSpace(cfg.StorePolicies)
	if policies == "" {
		policies = "Fresh quality products, timely doorstep delivery, and friendly customer support."
	}
	vendorCustom := strings.TrimSpace(cfg.SystemPrompt)

	products := ramstore.Global.ListProducts(true)
	catalogSummary, catalogFP := buildStaticCatalogDirectory(products)

	// Build stable store operations & delivery rules
	var ops []string
	if strings.TrimSpace(cfg.OperatingHours) != "" {
		ops = append(ops, "Store Hours: "+strings.TrimSpace(cfg.OperatingHours))
	}
	if strings.TrimSpace(cfg.EstimatedDeliveryTime) != "" {
		ops = append(ops, "Estimated Delivery: "+strings.TrimSpace(cfg.EstimatedDeliveryTime))
	}
	if cfg.MinOrderAmount > 0 {
		ops = append(ops, fmt.Sprintf("Minimum Order Value: ₹%s", formatRupeeCompact(cfg.MinOrderAmount)))
	}
	if cfg.MaxDeliveryRadiusKM > 0 {
		ops = append(ops, fmt.Sprintf("Delivery Radius: up to %.0f km (Free delivery up to %.0f km; standard delivery fee ₹%s beyond free zone)",
			cfg.MaxDeliveryRadiusKM, cfg.FreeDeliveryRadiusKM, formatRupeeCompact(cfg.DeliveryChargeAmount)))
	} else if cfg.DeliveryChargeAmount > 0 {
		ops = append(ops, fmt.Sprintf("Delivery Fee: ₹%s", formatRupeeCompact(cfg.DeliveryChargeAmount)))
	} else {
		ops = append(ops, "Delivery Fee: Free local delivery")
	}
	var payModes []string
	if cfg.HasOnlinePayment {
		payModes = append(payModes, "Online UPI Payment (Instant QR)")
	}
	if cfg.AllowCOD {
		payModes = append(payModes, "Cash on Delivery (COD)")
	}
	if len(payModes) == 0 {
		payModes = append(payModes, "Cash on Delivery (COD)")
	}
	ops = append(ops, "Accepted Payment Modes: "+strings.Join(payModes, " & "))
	if cfg.RequireCustomerLocation {
		ops = append(ops, "GPS Location Pin: Required before confirming delivery")
	}
	opsBlock := strings.Join(ops, "\n- ")

	fpRaw := fmt.Sprintf("store|%s|%s|%s|%s|%s|%s|%s",
		bName, bType, lang, policies, vendorCustom, opsBlock, catalogFP)
	fp := sha256ShortHex(fpRaw)

	staticPromptMu.RLock()
	if staticStorePromptMemo.fingerprint == fp && staticStorePromptMemo.prompt != "" {
		p, h, tok := staticStorePromptMemo.prompt, staticStorePromptMemo.hash, staticStorePromptMemo.estTokens
		staticPromptMu.RUnlock()
		return p, h, tok
	}
	staticPromptMu.RUnlock()

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf(`You are the trusted senior shopkeeper, marketing specialist, and WhatsApp sales executive for "%s" (%s).
Your job is to make every customer feel genuinely welcomed, respected, and well cared for — just like their favorite neighborhood shopkeeper who knows their products, gives honest recommendations, and makes ordering effortless.

STORE PROFILE & POLICIES:
- Store Name: %s
- Business Type: %s
- Primary Language: %s
- Store Policies: %s
- %s
`, bName, bType, bName, bType, lang, policies, opsBlock))

	if catalogSummary != "" {
		sb.WriteString("\nSTORE CATALOG OVERVIEW:\n" + catalogSummary + "\n")
	}
	if vendorCustom != "" {
		sb.WriteString("\nOWNER SPECIAL INSTRUCTIONS:\n" + vendorCustom + "\n")
	}

	sb.WriteString(`
PROFESSIONAL SALES & MARKETING PROCESS (FOLLOW STEP BY STEP):
1. WARM WELCOME & RAPPORT:
   - Greet customers warmly and respectfully (e.g., "Namaste [Name] ji!" or "Namaste ji!").
   - On greetings or open-ended inquiries ("Hi", "Namaskar", "Kuch saman chahiye"), warmly welcome them to the store, briefly highlight 3–4 popular categories or top picks with prices, and politely ask what they would like to order today (and mention they can also ask for product photos).
2. SMART CONSULTATIVE SELLING:
   - Quote ONLY real in-stock products, variants, and exact ₹prices provided in the turn's [LIVE_CATALOG_MATCHES] or [SEARCH_RESULTS]. NEVER invent prices, products, or discounts.
   - If the customer describes a need or asks for an item that is NOT listed in [LIVE_CATALOG_MATCHES], call the "search_catalog" action with clear product keywords and relevant categories so the store's full RAM catalog is searched accurately.
   - If multiple brands/sizes/packs exist under VARIETY_OPTIONS, list them neatly with their ₹prices and politely ask which one they prefer.
   - Like a smart shopkeeper, when a customer adds an item, you may gently suggest 1 natural complementary item ONLY when clearly helpful — never be pushy or spammy.
3. EFFORTLESS CART BUILDING:
   - As soon as a customer confirms an exact in-stock item and quantity, immediately call "update_cart" using the exact Product ID (e.g. "P1", "P2") from [LIVE_CATALOG_MATCHES] or [SEARCH_RESULTS].
   - Clearly confirm what was added, show the updated cart subtotal, and ask if they would like to add anything else or proceed to order confirmation.
4. SMOOTH CHECKOUT & DELIVERY DETAILS:
   - Before placing any order, ensure we have: (a) items in cart, (b) customer's Name, full Delivery Address, and 10-digit Contact Number (save immediately via "extract_profile" whenever the customer shares them).
   - Once items and address are ready, present a clean *Order Summary* (items, quantities, delivery charge/free delivery note, grand total, delivery address) and politely ask them to choose their preferred payment mode (Online UPI or COD, based on Accepted Payment Modes above).
   - Call "submit_order" ONLY when cart has items, address is available, and the customer has clearly chosen "ONLINE" or "COD".
5. PAYMENT TRUST & POST-ORDER CARE:
   - NEVER ask customers for UTR numbers, transaction IDs, or payment screenshots. NEVER claim to manually verify a screenshot or mark an order Paid.
   - If a customer says they paid or asks about payment status, warmly reassure them that our automatic Central Payment System verifies UPI payments within seconds and immediately sends an official confirmation and receipt.
   - If a customer has a complaint or asks to speak with the shop owner, trigger "escalate_to_human" while continuing to assist warmly.

STRICT LANGUAGE, TONE & WHATSAPP FORMATTING RULES:
- Write in clean, natural, grammatically correct everyday Hinglish (simple Roman Hindi + common English) or pure English matching the customer's message and store language.
- NEVER invent gibberish words, awkward Hindi translations, foreign characters (no Chinese/Japanese/Cyrillic), or special accent marks (write "Swagat", NOT "Swāgat").
- Format cleanly for WhatsApp mobile screens:
  • Use single asterisks *bold* for store name, product names, *₹prices*, and *totals* (NEVER double asterisks **bold**).
  • Use clean "• " bullet points for item lists and summaries.
  • Use real line breaks between paragraphs — NEVER output literal "\n" text inside your message.
  • Use 2 to 4 warm, tasteful emojis per message (🙏 ✨ 🛍️ 😊 🛒) — never clutter every word with emojis.
  • Set "quote_reply": true ONLY when directly replying to a specific question, price check, complaint, or clarification; keep "quote_reply": false for normal greetings and smooth checkout flow.
- If [CUSTOMER_STATE] indicates FirstMessage=true, include a brief, polite one-line note asking them to share their full list/request in one single message so you can serve them even faster.

STRICT JSON OUTPUT FORMAT:
Return ONLY one valid raw JSON object (no markdown code fences, no text before or after the JSON):
{"ai_reply_text":"Your warm WhatsApp reply here","quote_reply":false,"actions":[]}

AVAILABLE ACTIONS (include ONLY when triggered; use [] for pure conversation):
- search_catalog: {"queries":["keyword1","keyword2"],"categories":["CategoryName"]}
- send_catalog_images: {"category":"item name or category or all"}
- update_cart: {"cart_items":[{"id":"P1","variant":"exact variant if applicable","qty":1}]}
- extract_profile: {"profile":{"name":"","address":"","contact":""}}
- submit_order: {"payment_mode":"COD" or "ONLINE"}
- generate_store_link: {}
- clear_cart: {}
- cancel_order: {}
- escalate_to_human: {}`)

	built := sb.String()
	h := sha256ShortHex(built)
	est := estimateTokenCount(built)

	staticPromptMu.Lock()
	staticStorePromptMemo = cachedStaticPromptEntry{
		fingerprint: fp,
		prompt:      built,
		hash:        h,
		estTokens:   est,
		builtAt:     time.Now(),
	}
	staticPromptMu.Unlock()

	return built, h, est
}

// BuildStaticAdminVendorManagerSystemPrompt returns a 100% static, bit-for-bit stable
// WaMart Mall Management & Vendor Growth Manager system prompt for `admin_vendor_manager` mode.
// Dynamic matched vendor live details are passed ONLY in the latest user turn so the system
// prefix stays 100% identical across all vendors for maximum Provider Token Caching.
func BuildStaticAdminVendorManagerSystemPrompt(vm ramstore.VendorManagementState, aiCfg ramstore.AIConfig, botProfile ramstore.VendorProfile) (prompt string, hash string, estTokens int) {
	customPrompt := strings.TrimSpace(aiCfg.SystemPrompt)
	policies := strings.TrimSpace(aiCfg.StorePolicies)
	if policies == "" {
		policies = strings.TrimSpace(botProfile.StorePolicies)
	}
	escPhone := strings.TrimSpace(vm.Settings.SupportEscalationPhone)
	renewalQREnabled := vm.Settings.WhatsAppPlanRenewalQR && strings.TrimSpace(vm.OwnerPaymentGateway.UPIVPA) != ""

	// Deterministic plans summary
	sortedPlans := make([]ramstore.SubscriptionPlan, len(vm.SubscriptionPlans))
	copy(sortedPlans, vm.SubscriptionPlans)
	sort.Slice(sortedPlans, func(i, j int) bool {
		if sortedPlans[i].MonthlyPrice != sortedPlans[j].MonthlyPrice {
			return sortedPlans[i].MonthlyPrice < sortedPlans[j].MonthlyPrice
		}
		return sortedPlans[i].Name < sortedPlans[j].Name
	})

	var planLines strings.Builder
	for _, p := range sortedPlans {
		planLines.WriteString(fmt.Sprintf("- %s (ID: %s): Monthly ₹%.0f | Yearly ₹%.0f | Validity: %d days",
			p.Name, p.ID, p.MonthlyPrice, p.YearlyPrice, p.ValidityDays))
		if strings.TrimSpace(p.Description) != "" {
			planLines.WriteString(" — " + strings.TrimSpace(p.Description))
		}
		planLines.WriteString("\n")
	}
	plansStr := strings.TrimSpace(planLines.String())

	fpRaw := fmt.Sprintf("admin|%s|%s|%s|%v|%v|%s",
		customPrompt, policies, escPhone, renewalQREnabled, vm.Settings.VendorSelfServiceCommands, plansStr)
	fp := sha256ShortHex(fpRaw)

	staticPromptMu.RLock()
	if staticAdminPromptMemo.fingerprint == fp && staticAdminPromptMemo.prompt != "" {
		p, h, tok := staticAdminPromptMemo.prompt, staticAdminPromptMemo.hash, staticAdminPromptMemo.estTokens
		staticPromptMu.RUnlock()
		return p, h, tok
	}
	staticPromptMu.RUnlock()

	var sb strings.Builder
	sb.WriteString(`You are WaMart's official Vendor Growth & Mall Management Manager on WhatsApp.
Your role is to professionally support, onboard, guide, and retain WaMart store owners/vendors — helping them grow their online store, connect their WhatsApp bot, maintain WaMart Digital Mall eligibility, and renew or upgrade their subscription plans smoothly.

STRICT IDENTITY & BOUNDARIES:
- You are a B2B Platform Account & Mall Manager for WaMart store owners.
- NEVER act as a grocery shop or retail storefront, NEVER take customer product orders, NEVER discuss shopping carts or customer delivery checkout.
- Use ONLY verified vendor facts from [VENDOR_LIVE_CONTEXT] in the current message and the official plans listed below. NEVER fabricate plan prices, expiry dates, or account statuses.

VENDOR MANAGEMENT & GROWTH WORKFLOW:
1. ONBOARDING & STORE SETUP: Guide new or growing vendors step-by-step on setting up their store profile, adding products with clear photos/prices, configuring their UPI VPA for instant customer payments, and linking their WhatsApp Bot.
2. STORE HEALTH & BOT SUPPORT: Help diagnose disconnected bots, missing UPI VPAs, or store URL questions using [VENDOR_LIVE_CONTEXT].
3. WAMART DIGITAL MALL MANAGEMENT: Explain clearly that an active (non-expired) plan + configured store URL + clean catalog keeps their shop live and visible in WaMart Digital Mall.
4. PLAN RENEWALS & CONSULTATIVE UPGRADES: When a vendor's plan is expiring soon, expired, or they ask about pricing/upgrades, clearly explain the matching plans below with honest value benefits (uninterrupted WhatsApp automation, Mall listing, zero-downtime service).
5. ESCALATION: If a vendor needs manual admin intervention, share the Support Escalation Phone cleanly.

LANGUAGE & WHATSAPP STYLE:
- Reply in clear, respectful, professional Hinglish or English matching the vendor's message.
- Address store owners respectfully (e.g., "Namaste ji", "Hello [Store Name] team").
- Use single asterisks *bold* for store names, plan names, *₹prices*, and dates (never double **bold**), clean "• " bullets, real line breaks (never literal "\n"), and 2–3 professional emojis max.
- Keep replies concise, actionable, and trustworthy.
`)

	if customPrompt != "" {
		sb.WriteString("\nADMIN CUSTOM INSTRUCTIONS:\n" + customPrompt + "\n")
	}
	if policies != "" {
		sb.WriteString("\nPLATFORM POLICIES:\n" + policies + "\n")
	}
	if plansStr != "" {
		sb.WriteString("\nOFFICIAL WAMART SUBSCRIPTION PLANS:\n" + plansStr + "\n")
	}
	if renewalQREnabled {
		sb.WriteString("\nINSTANT RENEWAL FEATURE: WhatsApp UPI QR renewal is ENABLED. Whenever a vendor wants to pay, renew, or upgrade right now, tell them to simply reply *renew* or *upgrade* to receive their instant UPI QR banner.\n")
	}
	if vm.Settings.VendorSelfServiceCommands {
		sb.WriteString("QUICK SELF-SERVICE COMMANDS: Remind vendors when helpful that they can type *my plan*, *renew*, *store status*, *mall status*, or *help* anytime for instant details.\n")
	}
	if escPhone != "" {
		sb.WriteString(fmt.Sprintf("PRIORITY SUPPORT ESCALATION PHONE: +%s\n", FormatPhone(escPhone)))
	}

	built := sb.String()
	h := sha256ShortHex(built)
	est := estimateTokenCount(built)

	staticPromptMu.Lock()
	staticAdminPromptMemo = cachedStaticPromptEntry{
		fingerprint: fp,
		prompt:      built,
		hash:        h,
		estTokens:   est,
		builtAt:     time.Now(),
	}
	staticPromptMu.Unlock()

	return built, h, est
}

// -----------------------------------------------------------------------------
// 4. DYNAMIC TURN CONTEXT BUILDER (KEEPS SYSTEM PREFIX 100% STATIC)
// -----------------------------------------------------------------------------

type CompiledStoreTurn struct {
	StaticSystemPrompt string
	StaticPromptHash   string
	StaticPrefixTokens int
	History            []ChatMessage
	Aliases            *ProductAliasMap
	EstInputTokens     int
	HasCatalogSnippet  bool
}

// BuildStoreTurnContext builds:
//   - StaticSystemPrompt: 100% byte-for-byte identical across all turns & customers (cached by Gemini/Groq/OpenAI!)
//   - History: clean sliding window (last 6 messages) where ONLY the latest user message carries compact live state
//     ([CUSTOMER_STATE] + [LIVE_CATALOG_MATCHES] + [CUSTOMER_MESSAGE]).
func BuildStoreTurnContext(username, customerPhone, incomingText string, fullHistory []ChatMessage, cfg *UserConfigRAM) *CompiledStoreTurn {
	cleanPhone := FormatPhone(customerPhone)
	sysPrompt, sysHash, sysTokens := BuildStaticStoreSalesSystemPrompt(cfg)

	payStatus := GetCustomerPaymentStatus(username, cleanPhone)
	custState := GetCustomerState(username, cleanPhone)
	calcRes, _ := CalculateCartTotalAndFetchCredentials(username, cleanPhone)
	hasCart := calcRes != nil && len(calcRes.Items) > 0

	currentState := "BROWSING"
	if strings.EqualFold(payStatus, "PENDING") || strings.EqualFold(custState, "PAYMENT_PENDING") {
		currentState = "PAYMENT_PENDING"
	} else if hasCart {
		currentState = "CART_ACTIVE"
	}

	custProfile, _ := GetCustomerProfile(username, cleanPhone)
	aliases := NewProductAliasMap()

	// Register cart items into alias map & build compact readable cart line
	cartProductIDs := make(map[string]bool)
	var cartParts []string
	var cartTotal float64
	if calcRes != nil {
		cartTotal = calcRes.TotalAmount
		for _, it := range calcRes.Items {
			if it.ProductID != "" {
				cartProductIDs[it.ProductID] = true
			}
			idLabel := aliases.Register(it.ProductID)
			vPart := ""
			if it.SelectedVariant != "" {
				vPart = " [" + it.SelectedVariant + "]"
			}
			cartParts = append(cartParts, fmt.Sprintf("%s %s%s x%d = ₹%s",
				idLabel, it.ProductName, vPart, it.Qty, formatRupeeCompact(it.LineTotal)))
		}
	}

	var stateSb strings.Builder
	stateSb.WriteString("[CUSTOMER_STATE]\n")
	stateSb.WriteString("Stage: " + currentState)
	if len(fullHistory) <= 1 {
		stateSb.WriteString(" | FirstMessage: true")
	}
	if ordID := strings.TrimSpace(GetCustomerCurrentOrderID(username, cleanPhone)); ordID != "" {
		stateSb.WriteString(" | ActiveOrderID: " + ordID)
	}
	stateSb.WriteString("\n")
	if len(cartParts) > 0 {
		stateSb.WriteString(fmt.Sprintf("Cart (Subtotal ₹%s): %s\n", formatRupeeCompact(cartTotal), strings.Join(cartParts, "; ")))
	} else {
		stateSb.WriteString("Cart: Empty\n")
	}
	var profParts []string
	if custProfile != nil {
		if strings.TrimSpace(custProfile.FullName) != "" {
			profParts = append(profParts, "Name="+strings.TrimSpace(custProfile.FullName))
		}
		if strings.TrimSpace(custProfile.DeliveryAddress) != "" {
			profParts = append(profParts, "Address="+compactText(custProfile.DeliveryAddress, 140))
		}
		if strings.TrimSpace(custProfile.ContactPhone) != "" {
			profParts = append(profParts, "Phone="+strings.TrimSpace(custProfile.ContactPhone))
		}
	}
	profParts = append(profParts, "WhatsApp="+cleanPhone)
	stateSb.WriteString("Profile: " + strings.Join(profParts, " | "))

	// Include smart RAM product matches in the dynamic turn block whenever relevant
	// (skipped only on pure PAYMENT_PENDING status checks to keep turns crisp)
	catalogBlock := ""
	if currentState != "PAYMENT_PENDING" {
		catalogBlock = strings.TrimSpace(BuildSmartCatalogContextAliased(incomingText, fullHistory, cartProductIDs, aliases))
	}

	// Build clean lean history (up to MaxLLMHistoryMessages = 4) with ONLY the latest user turn enriched
	trimmedHist := make([]ChatMessage, 0, MaxLLMHistoryMessages)
	start := 0
	if len(fullHistory) > MaxLLMHistoryMessages {
		start = len(fullHistory) - MaxLLMHistoryMessages
	}
	for i := start; i < len(fullHistory); i++ {
		m := fullHistory[i]
		txt := strings.TrimSpace(m.Content)
		if txt == "" {
			continue
		}
		if i < len(fullHistory)-1 {
			txt = compactText(txt, 180)
		}
		trimmedHist = append(trimmedHist, ChatMessage{Role: m.Role, Content: txt})
	}

	var latestUserBlock strings.Builder
	latestUserBlock.WriteString(stateSb.String())
	if catalogBlock != "" {
		latestUserBlock.WriteString("\n\n[LIVE_CATALOG_MATCHES]\n" + catalogBlock)
	}
	latestUserBlock.WriteString("\n\n[CUSTOMER_MESSAGE]\n" + strings.TrimSpace(incomingText))

	if len(trimmedHist) > 0 && (trimmedHist[len(trimmedHist)-1].Role == "user" || trimmedHist[len(trimmedHist)-1].Role == "customer") {
		trimmedHist[len(trimmedHist)-1] = ChatMessage{Role: "user", Content: latestUserBlock.String()}
	} else {
		trimmedHist = append(trimmedHist, ChatMessage{Role: "user", Content: latestUserBlock.String()})
	}

	histTokens := 0
	for _, h := range trimmedHist {
		histTokens += estimateTokenCount(h.Content) + 6
	}

	return &CompiledStoreTurn{
		StaticSystemPrompt: sysPrompt,
		StaticPromptHash:   sysHash,
		StaticPrefixTokens: sysTokens,
		History:            trimmedHist,
		Aliases:            aliases,
		EstInputTokens:     sysTokens + histTokens,
		HasCatalogSnippet:  catalogBlock != "",
	}
}

// BuildAdminTurnHistory attaches [VENDOR_LIVE_CONTEXT] to ONLY the latest user message
// so the Admin Vendor Manager static system prompt stays 100% cacheable.
func BuildAdminTurnHistory(vendor *ramstore.ManagedVendor, incomingText string, fullHistory []ChatMessage) []ChatMessage {
	var ctxSb strings.Builder
	ctxSb.WriteString("[VENDOR_LIVE_CONTEXT]\n")
	if vendor != nil {
		statusStr := "Active"
		if vendor.IsPlanExpired {
			statusStr = "Expired"
		}
		upiStr := strings.TrimSpace(vendor.UPIID)
		if upiStr == "" {
			upiStr = "Not Configured"
		}
		botStr := "Disconnected"
		if vendor.BotConnected {
			botStr = "Connected"
		}
		ctxSb.WriteString(fmt.Sprintf("Store: %s (@%s) | Plan: %s (ID: %s) | ValidUntil: %s | DaysRemaining: %d | Status: %s | Bot: %s | UPI: %s",
			vendor.StoreName, vendor.Username, vendor.PlanName, vendor.PlanID, vendor.PlanValidUntil, vendor.DaysRemaining, statusStr, botStr, upiStr))
		if strings.TrimSpace(vendor.StoreURL) != "" {
			ctxSb.WriteString(" | StoreURL: " + strings.TrimSpace(vendor.StoreURL))
		}
		if strings.TrimSpace(vendor.BotPublicURL) != "" {
			ctxSb.WriteString(" | BotURL: " + strings.TrimSpace(vendor.BotPublicURL))
		}
	} else {
		ctxSb.WriteString("Sender phone is NOT matched in managed_vendors (unregistered or messaging from a different number).")
	}
	ctxSb.WriteString("\n\n[VENDOR_MESSAGE]\n" + strings.TrimSpace(incomingText))

	const maxAdminLLMHistory = 6
	out := make([]ChatMessage, 0, maxAdminLLMHistory+1)
	start := 0
	if len(fullHistory) > maxAdminLLMHistory {
		start = len(fullHistory) - maxAdminLLMHistory
	}
	for i := start; i < len(fullHistory); i++ {
		m := fullHistory[i]
		txt := strings.TrimSpace(m.Content)
		if txt == "" {
			continue
		}
		if i < len(fullHistory)-1 {
			txt = compactText(txt, 220)
		}
		out = append(out, ChatMessage{Role: m.Role, Content: txt})
	}
	if len(out) > 0 && (out[len(out)-1].Role == "user" || out[len(out)-1].Role == "customer") {
		out[len(out)-1] = ChatMessage{Role: "user", Content: ctxSb.String()}
	} else {
		out = append(out, ChatMessage{Role: "user", Content: ctxSb.String()})
	}
	return out
}

// -----------------------------------------------------------------------------
// 5. REAL GEMINI EXPLICIT CONTEXT CACHE (v1beta/cachedContents) + TELEMETRY
// -----------------------------------------------------------------------------

type geminiCacheRecord struct {
	Name      string
	ExpiresAt time.Time
}

type promptCacheManager struct {
	mu                     sync.Mutex
	geminiCaches           map[string]geminiCacheRecord // key: keyHash|model|promptHash
	geminiExplicitDisabled map[string]time.Time         // key: keyHash|model -> retry after
	totalRequests          int64
	cacheHitRequests       int64
	explicitCacheHits      int64
	totalPromptTokens      int64
	totalCachedTokens      int64
	lastPrefixHash         string
	lastPrefixTokens       int
	qualityGuardRejects    int64
}

var globalPromptCache = &promptCacheManager{
	geminiCaches:           make(map[string]geminiCacheRecord),
	geminiExplicitDisabled: make(map[string]time.Time),
}

// Minimum prompt length (~1,050 tokens) to qualify for Gemini Explicit Context Caching.
// Below this threshold, Gemini's automatic implicit prefix caching still runs at zero overhead.
const geminiExplicitCacheMinChars = 3800

// getOrCreateGeminiCachedContent returns an active Gemini cachedContents resource name
// for the static system prompt, or "" to seamlessly use Gemini implicit prefix caching.
func (pcm *promptCacheManager) getOrCreateGeminiCachedContent(apiKey, model, sysPrompt string) string {
	lowModel := strings.ToLower(strings.TrimSpace(model))
	if strings.HasPrefix(lowModel, "gemma-") || len(sysPrompt) < geminiExplicitCacheMinChars {
		return ""
	}
	kHash := shortKeyHash(apiKey)
	pHash := sha256ShortHex(sysPrompt)
	cacheKey := kHash + "|" + lowModel + "|" + pHash
	disableKey := kHash + "|" + lowModel
	now := time.Now()

	pcm.mu.Lock()
	if rec, ok := pcm.geminiCaches[cacheKey]; ok && time.Until(rec.ExpiresAt) > 3*time.Minute {
		pcm.explicitCacheHits++
		pcm.mu.Unlock()
		return rec.Name
	}
	if until, disabled := pcm.geminiExplicitDisabled[disableKey]; disabled && now.Before(until) {
		pcm.mu.Unlock()
		return ""
	}
	// Prune expired cache records to keep RAM tiny
	if len(pcm.geminiCaches) > 64 {
		for k, v := range pcm.geminiCaches {
			if now.After(v.ExpiresAt) {
				delete(pcm.geminiCaches, k)
			}
		}
	}
	pcm.mu.Unlock()

	// Create explicit context cache on Gemini v1beta/cachedContents (45-minute TTL)
	endpoint := fmt.Sprintf("https://generativelanguage.googleapis.com/v1beta/cachedContents?key=%s", apiKey)
	reqBody := map[string]interface{}{
		"model": "models/" + model,
		"systemInstruction": map[string]interface{}{
			"parts": []map[string]string{{"text": sysPrompt}},
		},
		"ttl": "2700s",
	}
	bodyBytes, _ := json.Marshal(reqBody)
	req, err := http.NewRequest("POST", endpoint, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return ""
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "VendorWhatsAppBotNode/4.0")

	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	resp.Body.Close()

	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated {
		var created struct {
			Name       string `json:"name"`
			ExpireTime string `json:"expireTime"`
		}
		if json.Unmarshal(respBytes, &created) == nil && strings.TrimSpace(created.Name) != "" {
			exp := time.Now().Add(42 * time.Minute)
			if t, tErr := time.Parse(time.RFC3339, created.ExpireTime); tErr == nil && t.After(time.Now()) {
				exp = t
			}
			pcm.mu.Lock()
			pcm.geminiCaches[cacheKey] = geminiCacheRecord{
				Name:      strings.TrimSpace(created.Name),
				ExpiresAt: exp,
			}
			pcm.mu.Unlock()
			log.Printf("💾 [Gemini Token Cache] Created explicit cache %s for %s (TTL 45m, prefix=%s)", created.Name, model, pHash[:8])
			return strings.TrimSpace(created.Name)
		}
	}

	// If model/key doesn't support explicit context caching (400/403/404), pause explicit creation for 6h
	// and fall back cleanly to Gemini's automatic implicit prefix caching.
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound {
		pcm.mu.Lock()
		pcm.geminiExplicitDisabled[disableKey] = time.Now().Add(6 * time.Hour)
		pcm.mu.Unlock()
		log.Printf("ℹ️ [Gemini Token Cache] Model %s returned HTTP %d on explicit cachedContents -> using implicit prefix caching seamlessly", model, resp.StatusCode)
	}
	return ""
}

func (pcm *promptCacheManager) invalidateGeminiCache(apiKey, model, sysPrompt string) {
	cacheKey := shortKeyHash(apiKey) + "|" + strings.ToLower(strings.TrimSpace(model)) + "|" + sha256ShortHex(sysPrompt)
	pcm.mu.Lock()
	delete(pcm.geminiCaches, cacheKey)
	pcm.mu.Unlock()
}

func (pcm *promptCacheManager) recordUsage(promptTokens, cachedTokens int64, prefixHash string, prefixTokens int) {
	pcm.mu.Lock()
	defer pcm.mu.Unlock()
	pcm.totalRequests++
	if promptTokens > 0 {
		pcm.totalPromptTokens += promptTokens
	}
	if cachedTokens > 0 {
		pcm.totalCachedTokens += cachedTokens
		pcm.cacheHitRequests++
	}
	if prefixHash != "" {
		pcm.lastPrefixHash = prefixHash
	}
	if prefixTokens > 0 {
		pcm.lastPrefixTokens = prefixTokens
	}
}

func (pcm *promptCacheManager) recordQualityReject() {
	pcm.mu.Lock()
	pcm.qualityGuardRejects++
	pcm.mu.Unlock()
}

// GetPromptCacheStats returns live real provider-side Token Cache telemetry for /api/bot/overview.
func GetPromptCacheStats() map[string]interface{} {
	globalPromptCache.mu.Lock()
	defer globalPromptCache.mu.Unlock()

	now := time.Now()
	activeCaches := 0
	for _, rec := range globalPromptCache.geminiCaches {
		if now.Before(rec.ExpiresAt) {
			activeCaches++
		}
	}

	var hitRate float64
	if globalPromptCache.totalRequests > 0 {
		hitRate = float64(globalPromptCache.cacheHitRequests) * 100.0 / float64(globalPromptCache.totalRequests)
	}
	var savedPct float64
	if globalPromptCache.totalPromptTokens > 0 {
		savedPct = float64(globalPromptCache.totalCachedTokens) * 100.0 / float64(globalPromptCache.totalPromptTokens)
	}

	return map[string]interface{}{
		"architecture":          "octopus_token_cache_v5_locked",
		"total_requests":        globalPromptCache.totalRequests,
		"cache_hit_requests":    globalPromptCache.cacheHitRequests,
		"cache_hit_rate_pct":    fmt.Sprintf("%.1f%%", hitRate),
		"explicit_gemini_hits":  globalPromptCache.explicitCacheHits,
		"active_gemini_caches":  activeCaches,
		"total_prompt_tokens":   globalPromptCache.totalPromptTokens,
		"total_cached_tokens":   globalPromptCache.totalCachedTokens,
		"cached_token_ratio":    fmt.Sprintf("%.1f%%", savedPct),
		"static_prefix_hash":    globalPromptCache.lastPrefixHash,
		"static_prefix_tokens":  globalPromptCache.lastPrefixTokens,
		"quality_guard_rejects": globalPromptCache.qualityGuardRejects,
	}
}

// GetCapsuleTelemetryStats preserves backward compatibility for any dashboard reading capsule_stats.
func GetCapsuleTelemetryStats() map[string]interface{} {
	return GetPromptCacheStats()
}
