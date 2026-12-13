package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"wa-server/central"
	"wa-server/ramstore"
	"wa-server/whatsapp"
)

// HealthHandler reports liveness for Render / Railway / Koyeb health checks.
func HealthHandler(w http.ResponseWriter, r *http.Request) {
	syncSt := ramstore.Global.GetSyncStatus()
	waSt := ramstore.Global.GetWhatsAppSession()
	vendor := ramstore.Global.GetVendor()
	canReply, pauseReason := ramstore.Global.CanAutoReply()
	storeOpen, closedReason := vendor.IsStoreOpenNow()

	respondJSON(w, 200, map[string]interface{}{
		"status":                  "ok",
		"mode":                    "stateless-ram-bot",
		"bot_mode":                ramstore.Global.GetBotMode(),
		"database":                "none",
		"sync_mode":               "event-driven-zero-polling",
		"chat_sync":               "ram-only-max-10",
		"bot_public_url":          syncSt.BotPublicURL,
		"central_sync":            syncSt.Connected,
		"whatsapp":                waSt.Status,
		"can_auto_reply":          canReply,
		"auto_reply_pause_reason": pauseReason,
		"store_open":              storeOpen,
		"store_closed_reason":     closedReason,
		"media_cache_entries":     whatsapp.GetMediaCacheSize(),
		"queue_depth":             syncSt.QueueDepth,
		"retry_buffer_depth":      syncSt.RetryBufferDepth,
		"stats":                   ramstore.Global.Stats(),
		"timestamp":               time.Now().UTC().Format(time.RFC3339),
	})
}

// BotOverviewHandler returns complete RAM telemetry, vendor metadata, Central Node status, governance gates, and WhatsApp session state.
func BotOverviewHandler(w http.ResponseWriter, r *http.Request) {
	vendor := ramstore.Global.GetVendor()
	ai := ramstore.Global.GetAI()
	pay := ramstore.Global.GetPayment()
	syncSt := ramstore.Global.GetSyncStatus()
	waSt := ramstore.Global.GetWhatsAppSession()

	// Refresh live whatsmeow connection state
	if client := whatsapp.GetVendorClient(); client != nil && client.Store != nil && client.Store.ID != nil {
		waSt.HasSession = true
		waSt.NeedsLogin = false
		waSt.DeviceJID = client.Store.ID.String()
		waSt.Phone = whatsapp.FormatPhone(client.Store.ID.User)
		if client.IsConnected() {
			waSt.Status = "Connected"
		} else {
			waSt.Status = "Connecting"
		}
	} else if qr := whatsapp.GetCurrentQRCode(); qr != "" {
		waSt.QRCode = qr
		waSt.Status = "QR_Ready"
		waSt.NeedsLogin = true
	}

	allKeys := ai.AllAPIKeys()
	primaryKey := ""
	if len(allKeys) > 0 {
		primaryKey = allKeys[0]
	}
	maskedKey := ""
	if len(primaryKey) > 8 {
		maskedKey = primaryKey[:4] + "••••" + primaryKey[len(primaryKey)-4:]
	} else if primaryKey != "" {
		maskedKey = "••••"
	}

	canReply, pauseReason := ramstore.Global.CanAutoReply()
	storeOpen, closedReason := vendor.IsStoreOpenNow()
	subValid, subReason := vendor.IsSubscriptionValid()

	bannerCached, bannerBytesSize, bannerCachedURL, bannerCachedUpdatedAt := ramstore.GlobalBannerCache.Stats()
	geminiPriority, groqText, groqAudio := whatsapp.GetModelPoolConfig()
	vm := ramstore.Global.GetVendorManagement()

	respondJSON(w, 200, map[string]interface{}{
		"status":   "success",
		"bot_mode": ramstore.Global.GetBotMode(),
		"sync":     syncSt,
		"vendor":   vendor,
		"governance": map[string]interface{}{
			"can_auto_reply":           canReply,
			"auto_reply_pause_reason":  pauseReason,
			"store_open":               storeOpen,
			"store_closed_reason":      closedReason,
			"holiday_mode":             vendor.HolidayMode,
			"operating_hours":          vendor.OperatingHours,
			"next_open_time":           vendor.NextOpenTime,
			"min_order_amount":         vendor.MinOrderAmount,
			"estimated_delivery_time":  vendor.EstimatedDeliveryTime,
			"subscription_valid":       subValid,
			"subscription_reason":      subReason,
			"subscription_valid_until": vendor.SubscriptionValidUntil,
			"admin_ai_allowed":         vendor.AdminAIAutoReplyAllowed == nil || *vendor.AdminAIAutoReplyAllowed,
			"admin_pause_reason":       vendor.AdminPauseReason,
		},
		"ai": map[string]interface{}{
			"provider":               ai.Provider,
			"model":                  ai.Model,
			"temperature":            ai.Temperature,
			"auto_reply":             ai.AutoReply,
			"import_catalog":         ai.ImportCatalog,
			"has_api_key":            len(allKeys) > 0,
			"api_key_count":          len(allKeys),
			"backup_api_key_count":   len(ai.BackupAPIKeys),
			"api_key_masked":         maskedKey,
			"system_prompt":          ai.SystemPrompt,
			"gemini_priority_models": geminiPriority,
			"groq_text_models":       groqText,
			"groq_audio_models":      groqAudio,
			"token_cache_stats":      whatsapp.GetPromptCacheStats(),
			"capsule_stats":          whatsapp.GetPromptCacheStats(),
		},
		"payment": map[string]interface{}{
			"enabled":                  pay.Enabled || pay.PaytmMID != "" || pay.MerchantVPA != "" || pay.UPIID != "" || pay.Gateway != "",
			"gateway":                  pay.Gateway,
			"upi_id":                   pay.UPIID,
			"merchant_vpa":             pay.MerchantVPA,
			"paytm_mid":                pay.PaytmMID,
			"payee_name":               pay.PayeeName,
			"merchant_phone":           pay.MerchantPhone,
			"local_qr_generation":      pay.LocalQRGeneration,
			"local_paytm_verify":       pay.LocalPaytmVerify,
			"paytm_status_url":         pay.PaytmStatusURL,
			"payment_confirm_endpoint": pay.PaymentConfirmEndpoint,
			"qr_only_mode":             pay.QROnlyMode,
			"send_payment_link":        pay.SendPaymentLink,
			"verify_endpoint":          pay.VerifyEndpoint,
			"verify_poll_interval_ms":  pay.VerifyPollIntervalMS,
			"verify_poll_timeout_ms":   pay.VerifyPollTimeoutMS,
			"banner_template":          pay.BannerTemplate,
			"banner_cache": map[string]interface{}{
				"cached":     bannerCached,
				"size_bytes": bannerBytesSize,
				"url":        bannerCachedURL,
				"updated_at": bannerCachedUpdatedAt,
			},
		},
		"vendor_management": map[string]interface{}{
			"settings": vm.Settings,
			"owner_payment_gateway": map[string]interface{}{
				"upi_vpa":          vm.OwnerPaymentGateway.UPIVPA,
				"paytm_mid_set":    strings.TrimSpace(vm.OwnerPaymentGateway.PaytmMID) != "",
				"payee_name":       vm.OwnerPaymentGateway.PayeeName,
			},
			"subscription_plans":   vm.SubscriptionPlans,
			"managed_vendor_count": len(vm.ManagedVendors),
			"updated_at":           vm.UpdatedAt,
		},
		"whatsapp":            waSt,
		"media_cache_entries": whatsapp.GetMediaCacheSize(),
		"stats":               ramstore.Global.Stats(),
	})
}

// BotGovernanceHandler updates store open/holiday/admin gates in RAM for quick local testing or Central push.
func BotGovernanceHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		respondJSON(w, 405, map[string]string{"status": "error", "message": "Method not allowed"})
		return
	}
	var req struct {
		IsOpen                  *bool    `json:"is_open"`
		HolidayMode             *bool    `json:"holiday_mode"`
		HolidayMessage          *string  `json:"holiday_message"`
		OperatingHours          *string  `json:"operating_hours"`
		NextOpenTime            *string  `json:"next_open_time"`
		MinOrderAmount          *float64 `json:"min_order_amount"`
		EstimatedDeliveryTime   *string  `json:"estimated_delivery_time"`
		SubscriptionActive      *bool    `json:"subscription_active"`
		AdminAIAutoReplyAllowed *bool    `json:"admin_ai_auto_reply_allowed"`
		AdminPauseReason        *string  `json:"admin_pause_reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Invalid JSON body"})
		return
	}

	v := ramstore.Global.GetVendor()
	if req.IsOpen != nil {
		v.IsOpen = req.IsOpen
	}
	if req.HolidayMode != nil {
		v.HolidayMode = *req.HolidayMode
	}
	if req.HolidayMessage != nil {
		v.HolidayMessage = *req.HolidayMessage
	}
	if req.OperatingHours != nil {
		v.OperatingHours = *req.OperatingHours
	}
	if req.NextOpenTime != nil {
		v.NextOpenTime = *req.NextOpenTime
	}
	if req.MinOrderAmount != nil {
		v.MinOrderAmount = *req.MinOrderAmount
	}
	if req.EstimatedDeliveryTime != nil {
		v.EstimatedDeliveryTime = *req.EstimatedDeliveryTime
	}
	if req.SubscriptionActive != nil {
		v.SubscriptionActive = req.SubscriptionActive
	}
	if req.AdminAIAutoReplyAllowed != nil {
		v.AdminAIAutoReplyAllowed = req.AdminAIAutoReplyAllowed
	}
	if req.AdminPauseReason != nil {
		v.AdminPauseReason = *req.AdminPauseReason
	}
	ramstore.Global.UpdateVendor(v)
	notifyDashboardSync("governance")

	canReply, pauseReason := ramstore.Global.CanAutoReply()
	storeOpen, closedReason := v.IsStoreOpenNow()
	respondJSON(w, 200, map[string]interface{}{
		"status":                  "success",
		"can_auto_reply":          canReply,
		"auto_reply_pause_reason": pauseReason,
		"store_open":              storeOpen,
		"store_closed_reason":     closedReason,
	})
}

// BotResyncHandler triggers an immediate full bootstrap pull from Central Brain Node into RAM & replays retry buffer.
func BotResyncHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		respondJSON(w, 405, map[string]string{"status": "error", "message": "Method not allowed"})
		return
	}

	waSession, err := central.Client.Bootstrap()
	if err != nil {
		respondJSON(w, 502, map[string]interface{}{
			"status":  "error",
			"message": "Central Brain Node sync failed: " + err.Error(),
		})
		return
	}

	// Replay any buffered outbound events missed during transient network issues
	go central.Client.ReplayRetryBuffer()

	// If WhatsApp isn't currently paired locally and Central Node returned a saved session, restore & connect it
	client := whatsapp.GetVendorClient()
	if (client == nil || client.Store == nil || client.Store.ID == nil) && waSession != nil && waSession.HasSession {
		_ = whatsapp.BootstrapWhatsAppEngine(waSession)
	}
	notifyDashboardSync("resync")

	respondJSON(w, 200, map[string]interface{}{
		"status":  "success",
		"message": "Vendor RAM state reconciled from Central Brain Node.",
		"stats":   ramstore.Global.Stats(),
	})
}

// BotConnectCentralHandler configures CENTRAL_NODE_URL + VENDOR_API_KEY at runtime and runs immediate bootstrap.
func BotConnectCentralHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		respondJSON(w, 405, map[string]string{"status": "error", "message": "Method not allowed"})
		return
	}
	var req struct {
		CentralNodeURL string `json:"central_node_url"`
		VendorAPIKey   string `json:"vendor_api_key"`
		BotPublicURL   string `json:"bot_public_url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Invalid JSON payload: " + err.Error()})
		return
	}
	if strings.TrimSpace(req.CentralNodeURL) == "" || strings.TrimSpace(req.VendorAPIKey) == "" {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "central_node_url and vendor_api_key are required"})
		return
	}

	central.Client.Configure(req.CentralNodeURL, req.VendorAPIKey, req.BotPublicURL, 0)
	waSession, err := central.Client.Bootstrap()
	if err != nil {
		respondJSON(w, 502, map[string]interface{}{
			"status":  "error",
			"message": "Connected credentials saved, but bootstrap request failed: " + err.Error(),
		})
		return
	}
	_ = whatsapp.BootstrapWhatsAppEngine(waSession)
	notifyDashboardSync("connect")

	respondJSON(w, 200, map[string]interface{}{
		"status":  "success",
		"message": "Connected to Central Brain Node and hydrated RAM store.",
		"stats":   ramstore.Global.Stats(),
	})
}

// --- RAM Cache Inspector Endpoints ---

func RAMProductsHandler(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, 200, map[string]interface{}{
		"status":   "success",
		"products": ramstore.Global.ListProducts(false),
	})
}

func RAMCustomersHandler(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, 200, map[string]interface{}{
		"status":    "success",
		"customers": ramstore.Global.ListCustomers(),
	})
}

func RAMCartsHandler(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, 200, map[string]interface{}{
		"status": "success",
		"carts":  ramstore.Global.ListActiveCarts(),
	})
}

func RAMOrdersHandler(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, 200, map[string]interface{}{
		"status": "success",
		"orders": ramstore.Global.ListOrders(),
	})
}

func RAMLeadsHandler(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, 200, map[string]interface{}{
		"status": "success",
		"leads":  ramstore.Global.ListLeads(),
	})
}

// --- Inbound Webhooks: Central Brain Node -> Vendor Bot Node (Website -> RAM -> WhatsApp) ---

func notifyDashboardSync(section string) {
	whatsapp.PushToLiveChat(ramstore.Global.GetVendor().Username, "", section, "ram_synced")
}

func markInboundReceived(section string) {
	ramstore.Global.UpdateSyncStatus(func(st *ramstore.SyncStatus) {
		st.InboundReceived++
		st.LastSyncAt = time.Now()
		st.Connected = true
	})
	notifyDashboardSync(section)
}

// unwrapSyncEnvelope unwraps optional {"data": {...}} envelope while preserving sibling keys.
func unwrapSyncEnvelope(bodyBytes []byte) (map[string]json.RawMessage, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(bodyBytes, &top); err != nil {
		return nil, err
	}
	if dataRaw, ok := top["data"]; ok && len(dataRaw) > 0 && string(dataRaw) != "null" {
		var inner map[string]json.RawMessage
		if err := json.Unmarshal(dataRaw, &inner); err == nil && len(inner) > 0 {
			merged := make(map[string]json.RawMessage, len(top)+len(inner))
			for k, v := range top {
				if k != "data" {
					merged[k] = v
				}
			}
			for k, v := range inner {
				merged[k] = v
			}
			return merged, nil
		}
	}
	return top, nil
}

func firstNonNullRaw(m map[string]json.RawMessage, keys ...string) (json.RawMessage, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok && len(v) > 0 && strings.TrimSpace(string(v)) != "null" {
			return v, true
		}
	}
	return nil, false
}

// SyncFullHandler accepts a full vendor state push from Central Brain Node into RAM.
// Parses every top-level section independently so a malformed item in one section never blocks hydrating the rest.
func SyncFullHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		respondJSON(w, 405, map[string]string{"status": "error", "message": "Method not allowed"})
		return
	}
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 16*1024*1024))
	if err != nil {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Failed to read request body: " + err.Error()})
		return
	}
	decoded, warnings, err := ramstore.DecodeBootstrapPayload(bodyBytes)
	if err != nil {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Invalid JSON body: " + err.Error()})
		return
	}

	ramstore.Global.HydrateFromBootstrap(decoded)
	if decoded.WhatsAppSession != nil && decoded.WhatsAppSession.HasSession {
		client := whatsapp.GetVendorClient()
		if client == nil || client.Store == nil || client.Store.ID == nil {
			_ = whatsapp.BootstrapWhatsAppEngine(&central.BootstrapWhatsAppSession{
				HasSession:        decoded.WhatsAppSession.HasSession,
				Status:            decoded.WhatsAppSession.Status,
				DeviceJID:         decoded.WhatsAppSession.DeviceJID,
				Phone:             decoded.WhatsAppSession.Phone,
				PushName:          decoded.WhatsAppSession.PushName,
				SessionBlobBase64: decoded.WhatsAppSession.SessionBlobBase64,
			})
		}
	}

	markInboundReceived("full")
	resp := map[string]interface{}{
		"status":   "success",
		"bot_mode": ramstore.Global.GetBotMode(),
		"stats":    ramstore.Global.Stats(),
	}
	if len(warnings) > 0 {
		resp["warnings"] = warnings
	}
	respondJSON(w, 200, resp)
}

// SyncVendorHandler merges ONLY the provided partial config slice(s) (vendor, ai, payment, vendor_management)
// into RAM without overwriting untouched fields or invalidating the static AI prefix token cache.
func SyncVendorHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		respondJSON(w, 405, map[string]string{"status": "error", "message": "Method not allowed"})
		return
	}
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	if err != nil {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Failed to read request body: " + err.Error()})
		return
	}
	sectionMap, err := unwrapSyncEnvelope(bodyBytes)
	if err != nil {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Invalid JSON body: " + err.Error()})
		return
	}

	var warnings []string
	var slicesUpdated []string
	systemPromptChanged := false

	// 0. Optional bot_mode (top-level or inside vendor slice)
	if bmRaw, ok := firstNonNullRaw(sectionMap, "bot_mode"); ok {
		if m := ramstore.NormalizeBotMode(ramstore.ParseFlexString(bmRaw)); m != "" {
			ramstore.Global.SetBotMode(m)
		}
	}

	// Slice B: Vendor store profile / hours / holiday / delivery rules
	if vRaw, ok := firstNonNullRaw(sectionMap, "vendor", "business", "store"); ok {
		var vm map[string]json.RawMessage
		if json.Unmarshal(vRaw, &vm) == nil {
			if bmRaw, hasBM := firstNonNullRaw(vm, "bot_mode"); hasBM {
				if m := ramstore.NormalizeBotMode(ramstore.ParseFlexString(bmRaw)); m != "" {
					ramstore.Global.SetBotMode(m)
				}
			}
		}
		if err := ramstore.Global.MergeVendorPartialRaw(vRaw); err != nil {
			warnings = append(warnings, err.Error())
		} else {
			slicesUpdated = append(slicesUpdated, "vendor")
		}
	}

	// Slice A: AI provider / keys / model / temperature / system_prompt
	if aiRaw, ok := firstNonNullRaw(sectionMap, "ai", "ai_config", "ai_settings"); ok {
		changed, err := ramstore.Global.MergeAIPartialRaw(aiRaw)
		if err != nil {
			warnings = append(warnings, err.Error())
		} else {
			systemPromptChanged = changed
			slicesUpdated = append(slicesUpdated, "ai")
		}
	}

	// Slice C: Payment / UPI / Paytm MID / Universal QR Banner template
	payRaw, hasPay := firstNonNullRaw(sectionMap, "payment", "payment_config", "payment_settings")
	topBannerRaw, hasTopBanner := firstNonNullRaw(sectionMap, "banner_template")
	topBannerURLRaw, hasTopBannerURL := firstNonNullRaw(sectionMap, "universal_qr_banner_url", "qr_banner_url")
	if hasPay || hasTopBanner || hasTopBannerURL {
		if err := ramstore.Global.MergePaymentPartialRaw(payRaw, topBannerRaw, topBannerURLRaw); err != nil {
			warnings = append(warnings, err.Error())
		} else {
			slicesUpdated = append(slicesUpdated, "payment")
		}
	}

	// Slice D: Admin Bot vendor_management (settings, owner_payment_gateway, subscription_plans, managed_vendors)
	if vmRaw, ok := firstNonNullRaw(sectionMap, "vendor_management"); ok {
		newVendors, vmWarnings, err := ramstore.Global.MergeVendorManagementPartialRaw(vmRaw)
		if err != nil {
			warnings = append(warnings, err.Error())
		} else {
			slicesUpdated = append(slicesUpdated, "vendor_management")
			warnings = append(warnings, vmWarnings...)
			if len(newVendors) > 0 {
				whatsapp.SendOnboardingWelcomesIfEnabled(newVendors)
			}
		}
	}

	markInboundReceived("vendor")
	resp := map[string]interface{}{
		"status":                "success",
		"bot_mode":              ramstore.Global.GetBotMode(),
		"slices_updated":        slicesUpdated,
		"system_prompt_changed": systemPromptChanged,
		"message":               "Vendor configuration slice(s) merged into RAM",
		"stats":                 ramstore.Global.Stats(),
	}
	if len(warnings) > 0 {
		resp["warnings"] = warnings
	}
	respondJSON(w, 200, resp)
}

// SyncProductsHandler replaces or upserts/deletes products (with variants, image URLs & live stock) in RAM.
func SyncProductsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		respondJSON(w, 405, map[string]string{"status": "error", "message": "Method not allowed"})
		return
	}
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 12*1024*1024))
	if err != nil {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Failed to read request body: " + err.Error()})
		return
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(bodyBytes, &rawMap); err != nil {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Invalid JSON body: " + err.Error()})
		return
	}

	action := strings.ToLower(ramstore.ParseFlexString(rawMap["action"]))
	productID := ramstore.ParseFlexString(rawMap["product_id"])
	if productID == "" {
		productID = ramstore.ParseFlexString(rawMap["id"])
	}

	var warnings []string
	var products []ramstore.Product
	hasProductsKey := false
	if pRaw, ok := rawMap["products"]; ok && len(pRaw) > 0 && string(pRaw) != "null" {
		hasProductsKey = true
		var wList []string
		products, wList = ramstore.DecodeProducts(pRaw)
		warnings = append(warnings, wList...)
	}
	var singleProd *ramstore.Product
	if pRaw, ok := rawMap["product"]; ok && len(pRaw) > 0 && string(pRaw) != "null" {
		p, err := ramstore.DecodeProduct(pRaw)
		if err != nil {
			respondJSON(w, 400, map[string]string{"status": "error", "message": "Invalid product JSON: " + err.Error()})
			return
		}
		singleProd = &p
		if productID == "" && p.ID != "" {
			productID = p.ID
		}
	}

	switch action {
	case "delete":
		if productID != "" {
			ramstore.Global.DeleteProduct(productID)
		}
	case "upsert":
		if singleProd != nil {
			ramstore.Global.UpsertProduct(*singleProd)
		}
		for _, p := range products {
			ramstore.Global.UpsertProduct(p)
		}
	default:
		if hasProductsKey {
			ramstore.Global.ReplaceProducts(products)
		} else if singleProd != nil {
			ramstore.Global.UpsertProduct(*singleProd)
		}
	}

	markInboundReceived("products")
	resp := map[string]interface{}{
		"status":        "success",
		"product_count": len(ramstore.Global.ListProducts(false)),
	}
	if len(warnings) > 0 {
		resp["warnings"] = warnings
	}
	respondJSON(w, 200, resp)
}

// SyncCustomerHandler handles customer CRM upsert, phone re-keying (original_phone -> phone), and silent delete in RAM.
func SyncCustomerHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		respondJSON(w, 405, map[string]string{"status": "error", "message": "Method not allowed"})
		return
	}
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	if err != nil {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Failed to read request body: " + err.Error()})
		return
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(bodyBytes, &rawMap); err != nil {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Invalid JSON body: " + err.Error()})
		return
	}

	action := strings.ToLower(strings.TrimSpace(ramstore.ParseFlexString(rawMap["action"])))
	if action == "" {
		action = "upsert"
	}

	targetRaw := json.RawMessage(bodyBytes)
	var nestedMap map[string]json.RawMessage
	if cRaw, ok := rawMap["customer"]; ok && len(cRaw) > 0 && string(cRaw) != "null" {
		targetRaw = cRaw
		_ = json.Unmarshal(cRaw, &nestedMap)
	}

	extractField := func(keys ...string) string {
		if nestedMap != nil {
			if r, ok := firstNonNullRaw(nestedMap, keys...); ok {
				if v := ramstore.ParseFlexString(r); v != "" {
					return v
				}
			}
		}
		if r, ok := firstNonNullRaw(rawMap, keys...); ok {
			return ramstore.ParseFlexString(r)
		}
		return ""
	}

	// Silent delete: evict customer profile, active cart, and short RAM chat context. Never send WhatsApp.
	if action == "delete" {
		phone := extractField("phone", "wa_number", "customer_phone", "original_phone", "mobile")
		cleanPhone := ramstore.NormalizePhone(phone)
		if cleanPhone == "" {
			respondJSON(w, 400, map[string]string{"status": "error", "message": "customer phone is required for delete"})
			return
		}
		deleted := ramstore.Global.DeleteCustomer(cleanPhone)
		markInboundReceived("customer")
		respondJSON(w, 200, map[string]interface{}{
			"status":  "success",
			"action":  "delete",
			"deleted": deleted,
			"phone":   cleanPhone,
		})
		return
	}

	target, err := ramstore.DecodeCustomer(targetRaw)
	if err != nil || target == nil {
		msg := "Invalid customer JSON"
		if err != nil {
			msg = "Invalid customer JSON: " + err.Error()
		}
		respondJSON(w, 400, map[string]string{"status": "error", "message": msg})
		return
	}
	if strings.TrimSpace(target.WANumber) == "" {
		target.WANumber = extractField("phone", "wa_number", "customer_phone", "mobile")
	}
	if ramstore.NormalizePhone(target.WANumber) == "" {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "customer phone / wa_number is required"})
		return
	}
	if target.Source == "" {
		target.Source = "website"
	}

	// Re-key customer profile, active cart & RAM chat history if phone number was changed in Central CRM
	originalPhone := extractField("original_phone", "old_phone", "previous_phone")
	rekeyed := false
	if originalPhone != "" && ramstore.NormalizePhone(originalPhone) != ramstore.NormalizePhone(target.WANumber) {
		rekeyed = ramstore.Global.RekeyCustomer(originalPhone, target.WANumber)
	}

	saved := ramstore.Global.UpsertCustomer(target)
	markInboundReceived("customer")
	respondJSON(w, 200, map[string]interface{}{
		"status":   "success",
		"action":   action,
		"rekeyed":  rekeyed,
		"customer": saved,
	})
}

// SyncCartHandler silently syncs live storefront customer cart changes (supporting both nested cart:{items} and top-level items) into RAM.
func SyncCartHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		respondJSON(w, 405, map[string]string{"status": "error", "message": "Method not allowed"})
		return
	}
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	if err != nil {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Failed to read request body: " + err.Error()})
		return
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(bodyBytes, &rawMap); err != nil {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Invalid JSON body: " + err.Error()})
		return
	}

	phone := ramstore.ParseFlexString(rawMap["customer_phone"])
	if phone == "" {
		phone = ramstore.ParseFlexString(rawMap["phone"])
	}
	if phone == "" {
		phone = ramstore.ParseFlexString(rawMap["wa_number"])
	}
	if phone == "" {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "customer_phone is required"})
		return
	}

	replaceAll := ramstore.ParseFlexBool(rawMap["replace"], true)
	var itemsRaw json.RawMessage

	// Support Central Node nested format: { "customer_phone": "...", "cart": { "items": [...], "total_amount": 499 } }
	if cartRaw, ok := firstNonNullRaw(rawMap, "cart"); ok {
		trimmed := strings.TrimSpace(string(cartRaw))
		if strings.HasPrefix(trimmed, "{") {
			var cartMap map[string]json.RawMessage
			if json.Unmarshal(cartRaw, &cartMap) == nil {
				if rItems, hasItems := firstNonNullRaw(cartMap, "items", "cart_items"); hasItems {
					itemsRaw = rItems
				}
				if rRep, hasRep := firstNonNullRaw(cartMap, "replace"); hasRep {
					replaceAll = ramstore.ParseFlexBool(rRep, replaceAll)
				}
			}
		} else if strings.HasPrefix(trimmed, "[") {
			itemsRaw = cartRaw
		}
	}
	if len(itemsRaw) == 0 {
		if rItems, ok := firstNonNullRaw(rawMap, "items", "cart_items"); ok {
			itemsRaw = rItems
		}
	}

	items, warnings := ramstore.DecodeCartItems(itemsRaw)
	for i := range items {
		if items[i].Source == "" {
			items[i].Source = "website"
		}
	}

	if len(items) == 0 && replaceAll {
		ramstore.Global.ClearCart(phone)
		markInboundReceived("cart")
		respondJSON(w, 200, map[string]interface{}{"status": "success", "items": []interface{}{}, "total_amount": 0})
		return
	}

	updated, total := ramstore.Global.UpsertCartItems(phone, items, replaceAll)
	markInboundReceived("cart")
	resp := map[string]interface{}{
		"status":       "success",
		"items":        updated,
		"total_amount": total,
	}
	if len(warnings) > 0 {
		resp["warnings"] = warnings
	}
	respondJSON(w, 200, resp)
}

// SyncOrderHandler receives full order lifecycle, edit, and delete pushes from Central Brain Node.
// Enforces strict notify_whatsapp anti-duplicate rules, verbatim custom_message/whatsapp_message delivery,
// silent order.deleted cache eviction, and immediate Paytm poller cancellation.
func SyncOrderHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		respondJSON(w, 405, map[string]string{"status": "error", "message": "Method not allowed"})
		return
	}
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	if err != nil {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Failed to read request body: " + err.Error()})
		return
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(bodyBytes, &rawMap); err != nil {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Invalid JSON body: " + err.Error()})
		return
	}

	eventName := ramstore.ParseFlexString(rawMap["event"])
	ev := strings.ToLower(strings.TrimSpace(eventName))
	notifyPtr := ramstore.ParseFlexBoolPtr(rawMap["notify_whatsapp"])

	topOrderID := ramstore.ParseFlexString(rawMap["order_id"])
	if topOrderID == "" {
		topOrderID = ramstore.ParseFlexString(rawMap["id"])
	}

	var orderMap map[string]json.RawMessage
	orderRaw := json.RawMessage(bodyBytes)
	if oRaw, ok := rawMap["order"]; ok && len(oRaw) > 0 && strings.TrimSpace(string(oRaw)) != "null" {
		orderRaw = oRaw
		_ = json.Unmarshal(oRaw, &orderMap)
	}

	// 1. Handle event == "order.deleted": silent RAM eviction + stop poller, NEVER send WhatsApp.
	if ev == "order.deleted" {
		delID := topOrderID
		if delID == "" && orderMap != nil {
			if rID, ok := firstNonNullRaw(orderMap, "order_id", "id"); ok {
				delID = ramstore.ParseFlexString(rID)
			}
		}
		if strings.TrimSpace(delID) == "" {
			respondJSON(w, 400, map[string]string{"status": "error", "message": "order_id is required for order.deleted"})
			return
		}
		whatsapp.StopPaymentVerificationPoller(delID)
		deleted := ramstore.Global.DeleteOrder(delID)
		markInboundReceived("order")
		respondJSON(w, 200, map[string]interface{}{
			"status":   "success",
			"event":    "order.deleted",
			"deleted":  deleted,
			"order_id": delID,
		})
		return
	}

	ord, err := ramstore.DecodeOrder(orderRaw)
	if err != nil || ord == nil {
		msg := "Invalid order JSON"
		if err != nil {
			msg = "Invalid order JSON: " + err.Error()
		}
		respondJSON(w, 400, map[string]string{"status": "error", "message": msg})
		return
	}
	if strings.TrimSpace(ord.OrderID) == "" && topOrderID != "" {
		ord.OrderID = topOrderID
	}
	if strings.TrimSpace(ord.OrderID) == "" {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "order_id is required"})
		return
	}
	if ord.Source == "" {
		ord.Source = "website"
	}

	// Extract optional verbatim WhatsApp message override from Central Node
	customMsg := ramstore.ParseFlexString(rawMap["whatsapp_message"])
	if customMsg == "" {
		customMsg = ramstore.ParseFlexString(rawMap["custom_message"])
	}
	if customMsg == "" && orderMap != nil {
		if rMsg, ok := firstNonNullRaw(orderMap, "whatsapp_message", "custom_message"); ok {
			customMsg = ramstore.ParseFlexString(rMsg)
		}
	}
	customMsg = strings.TrimSpace(customMsg)

	// Central Node is strictly authoritative for order fulfillment status, edits & delivery partner fields
	saved, statusChanged := ramstore.Global.UpsertOrderFromCentral(ord)
	if saved != nil && saved.CustomerPhone != "" {
		ramstore.Global.UpsertCustomer(&ramstore.Customer{
			WANumber:         saved.CustomerPhone,
			JID:              saved.JID,
			FullName:         saved.CustomerName,
			DeliveryAddress:  saved.DeliveryAddress,
			ContactPhone:     saved.DeliveryPhone,
			LastOrderDetails: fmt.Sprintf("Order #%s (₹%.2f • %s)", saved.OrderID, saved.TotalAmount, saved.OrderStatus),
			Source:           saved.Source,
		})
		if ev == "order.created" || ev == "order.paid" || ev == "order.confirmed" || strings.EqualFold(saved.OrderStatus, "CONFIRMED") {
			ramstore.Global.ClearCart(saved.CustomerPhone)
		}
	}

	markInboundReceived("order")

	isPaidOrConfirmedEvent := ev == "order.paid" || ev == "order.confirmed"
	isPaidOrConfirmedState := isPaidOrConfirmedEvent ||
		(saved != nil && (strings.EqualFold(saved.PaymentStatus, "PAID") || strings.EqualFold(saved.OrderStatus, "CONFIRMED")))
	isTerminalNegative := ev == "order.cancelled" || ev == "order.rejected" ||
		(saved != nil && (strings.EqualFold(saved.OrderStatus, "CANCELLED") || strings.EqualFold(saved.OrderStatus, "REJECTED") ||
			strings.EqualFold(saved.PaymentStatus, "CANCELLED") || strings.EqualFold(saved.PaymentStatus, "FAILED")))

	// Immediately stop any active 3-second local payment poller on paid/confirmed/cancelled/rejected
	if saved != nil && (isPaidOrConfirmedState || isTerminalNegative) {
		whatsapp.StopPaymentVerificationPoller(saved.OrderID)
	}

	// Extract optional txn_id from webhook body or nested order object
	txnID := ramstore.ParseFlexString(rawMap["txn_id"])
	if txnID == "" {
		txnID = ramstore.ParseFlexString(rawMap["transaction_id"])
	}
	if txnID == "" && saved != nil && saved.TxnID != "" {
		txnID = saved.TxnID
	}
	if txnID == "" && orderMap != nil {
		if rTx, ok := firstNonNullRaw(orderMap, "txn_id", "transaction_id", "utr"); ok {
			txnID = ramstore.ParseFlexString(rTx)
		}
	}

	notified := false
	if saved != nil && saved.CustomerPhone != "" {
		vendorUser := ramstore.Global.GetVendor().Username
		if isPaidOrConfirmedEvent {
			_ = whatsapp.SetCustomerState(vendorUser, saved.CustomerPhone, "ORDER_CONFIRMED")
			if strings.EqualFold(saved.PaymentStatus, "PAID") || ev == "order.paid" {
				_ = whatsapp.SetCustomerPaymentStatus(vendorUser, saved.CustomerPhone, "PAID")
			}
			_ = whatsapp.SetCustomerCurrentOrderID(vendorUser, saved.CustomerPhone, "")
			ramstore.Global.ClearCart(saved.CustomerPhone)
		}

		// STRICT ANTI-DUPLICATE & notify_whatsapp RULE:
		// - If notify_whatsapp is explicitly false -> NEVER send WhatsApp.
		// - For order.updated -> ONLY send if notify_whatsapp == true.
		// - For order.paid / order.confirmed -> ONLY send if notify_whatsapp == true AND dedup gate passes.
		// - For other events -> follow notify_whatsapp when provided; otherwise notify only on status change or order.created.
		shouldNotify := false
		if notifyPtr != nil {
			shouldNotify = *notifyPtr
		} else if ev == "order.updated" || isPaidOrConfirmedEvent {
			shouldNotify = false
		} else {
			shouldNotify = statusChanged || ev == "order.created"
		}

		if shouldNotify {
			// Apply strict paid/confirmed deduplication so local poller + webhook never double-send receipts
			canSend := true
			if isPaidOrConfirmedEvent || ev == "order.created" {
				canSend = whatsapp.MarkOrderPaidNotifiedOnce(saved.OrderID)
			}
			if canSend {
				notified = true
				if customMsg != "" {
					// Send Central Node's custom_message / whatsapp_message VERBATIM
					go func(phone, msg, vUser string) {
						client := whatsapp.GetAnyLoggedInClient()
						if client == nil {
							return
						}
						whatsapp.WaitOutboundSendPace()
						if err := whatsapp.SendMessage(client, phone, msg); err != nil {
							log.Printf("⚠️ [/api/sync/order] Failed sending verbatim WhatsApp alert to %s: %v", phone, err)
							return
						}
						whatsapp.PushToLiveChat(vUser, phone, msg, "outgoing_ai")
						summary := whatsapp.SummarizeForRAMChat(msg, 160)
						if summary != "" {
							whatsapp.SaveCustomerChatAndPrune(vUser, phone, "assistant", summary)
						}
					}(saved.CustomerPhone, customMsg, vendorUser)
				} else if isPaidOrConfirmedEvent {
					go func(o *ramstore.Order, tx string) {
						whatsapp.SendPaidOrderConfirmationWhatsApp(o.OrderID, o.CustomerPhone, o.CustomerName, o.DeliveryAddress, tx, o.TotalAmount)
					}(saved, txnID)
				} else if ev == "order.created" {
					_ = whatsapp.SetCustomerState(vendorUser, saved.CustomerPhone, "ORDER_CONFIRMED")
					_ = whatsapp.SetCustomerCurrentOrderID(vendorUser, saved.CustomerPhone, "")
					ramstore.Global.ClearCart(saved.CustomerPhone)
					go func(o *ramstore.Order) {
						_ = whatsapp.TriggerWebOrderConfirmationPush(vendorUser, o.CustomerPhone, o.OrderID, o.TotalAmount)
					}(saved)
				} else if saved.OrderStatus != "" {
					go func(o *ramstore.Order) {
						_ = whatsapp.SendOrderStatusUpdateWhatsApp(vendorUser, o.JID, o.CustomerPhone, o.OrderID, o.OrderStatus)
					}(saved)
				}
			}
		}
	}

	respondJSON(w, 200, map[string]interface{}{
		"status":         "success",
		"event":          ev,
		"status_changed": statusChanged,
		"notified":       notified,
		"order":          saved,
	})
}

// SyncSendMessageHandler lets Central Brain Node send direct WhatsApp alerts, broadcasts, or Admin renewal/approval alerts.
// Supports phone or customer_phone, safe image URL validation with automatic text fallback, gentle burst pacing,
// 503 when disconnected, and brief 1-line RAM chat context without polluting the AI system prompt.
func SyncSendMessageHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		respondJSON(w, 405, map[string]string{"status": "error", "message": "Method not allowed"})
		return
	}
	var req struct {
		Phone         string `json:"phone"`
		CustomerPhone string `json:"customer_phone"`
		WANumber      string `json:"wa_number"`
		Message       string `json:"message"`
		ImageURL      string `json:"image_url"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2*1024*1024)).Decode(&req); err != nil {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Invalid JSON body: " + err.Error()})
		return
	}

	rawPhone := strings.TrimSpace(req.Phone)
	if rawPhone == "" {
		rawPhone = strings.TrimSpace(req.CustomerPhone)
	}
	if rawPhone == "" {
		rawPhone = strings.TrimSpace(req.WANumber)
	}
	normalizedPhone := ramstore.NormalizePhone(rawPhone)
	if len(normalizedPhone) < 10 {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "Valid phone or customer_phone is required"})
		return
	}

	msgText := strings.TrimSpace(req.Message)
	imgURL := strings.TrimSpace(req.ImageURL)
	if msgText == "" && imgURL == "" {
		respondJSON(w, 400, map[string]string{"status": "error", "message": "message or image_url is required"})
		return
	}

	client := whatsapp.GetAnyLoggedInClient()
	if client == nil || !client.IsLoggedIn() {
		respondJSON(w, 503, map[string]string{"status": "error", "message": "WhatsApp not connected"})
		return
	}
	if err := whatsapp.EnsureConnected(client); err != nil {
		respondJSON(w, 503, map[string]string{"status": "error", "message": "WhatsApp not connected"})
		return
	}

	// Gentle serialized pacing for broadcast bursts so WhatsApp rate limits are never triggered
	whatsapp.WaitOutboundSendPace()

	var sendErr error
	fallbackText := false
	if imgURL != "" {
		if valErr := ramstore.ValidateExternalHTTPURL(imgURL); valErr != nil {
			sendErr = valErr
		} else {
			sendErr = whatsapp.SendImageFromURL(client, normalizedPhone, imgURL, msgText)
		}
		if sendErr != nil {
			log.Printf("⚠️ [/api/sync/send-message] Image delivery failed for %s (%v); falling back to text", normalizedPhone, sendErr)
			if msgText != "" {
				sendErr = whatsapp.SendMessage(client, normalizedPhone, msgText)
				if sendErr == nil {
					fallbackText = true
				}
			}
		}
	} else {
		sendErr = whatsapp.SendMessage(client, normalizedPhone, msgText)
	}

	if sendErr != nil {
		respondJSON(w, 502, map[string]string{"status": "error", "message": sendErr.Error()})
		return
	}

	vendorUser := ramstore.Global.GetVendor().Username
	if strings.TrimSpace(vendorUser) == "" {
		vendorUser = ramstore.Global.GetBotMode()
	}
	liveLog := msgText
	if liveLog == "" && imgURL != "" {
		liveLog = "[Image sent]"
	}
	whatsapp.PushToLiveChat(vendorUser, normalizedPhone, liveLog, "outgoing_ai")

	// Store ONLY a brief 1-line summary in the customer's 10-message RAM window (never alter AI system prompt)
	briefSummary := whatsapp.SummarizeForRAMChat(liveLog, 160)
	if briefSummary != "" {
		go whatsapp.SaveCustomerChatAndPrune(vendorUser, normalizedPhone, "assistant", briefSummary)
	}
	markInboundReceived("send_message")

	resp := map[string]interface{}{
		"status":   "success",
		"sent":     true,
		"phone":    normalizedPhone,
		"bot_mode": ramstore.Global.GetBotMode(),
	}
	if fallbackText {
		resp["fallback_text"] = true
	}
	respondJSON(w, 200, resp)
}
