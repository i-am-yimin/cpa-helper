package app

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	loginVaultEnvKey        = "CPA_HELPER_LOGIN_VAULT_KEY"
	loginVaultMinKeyLen     = 16
	loginVaultCipherPrefix  = "v1:"
	loginVaultBatchMaxBytes = 256 * 1024
	loginVaultBatchMaxLines = 500
	loginVaultMaxURLLen     = 2048
	totpPeriodSeconds       = 30
)

type codexLoginSecret struct {
	Email      string `json:"email"`
	Password   string `json:"password,omitempty"`
	TOTPSecret string `json:"totp_secret,omitempty"`
	TwoFAURL   string `json:"twofa_url,omitempty"`
}

type codexTOTPView struct {
	Code             string `json:"code"`
	Period           int    `json:"period"`
	RemainingSeconds int    `json:"remaining_seconds"`
	ExpiresAt        int64  `json:"expires_at"`
}

type codexLoginCredentialRow struct {
	AuthName    string
	EmailMasked string
	HasPassword bool
	HasTOTP     bool
	Ciphertext  string
	UpdatedAt   int64
}

type codexLoginCredentialView struct {
	VaultConfigured bool           `json:"vault_configured"`
	Configured      bool           `json:"configured"`
	Email           string         `json:"email,omitempty"`
	EmailMasked     string         `json:"email_masked,omitempty"`
	HasPassword     bool           `json:"has_password"`
	HasTOTP         bool           `json:"has_totp"`
	HasTwoFAURL     bool           `json:"has_twofa_url"`
	TwoFAURL        string         `json:"twofa_url,omitempty"`
	UpdatedAt       int64          `json:"updated_at,omitempty"`
	TOTP            *codexTOTPView `json:"totp,omitempty"`
	DecryptError    string         `json:"decrypt_error,omitempty"`
}

type codexLoginCredentialSaveRequest struct {
	RawLine       string `json:"raw_line"`
	Email         string `json:"email"`
	Password      string `json:"password"`
	TOTPSecret    string `json:"totp_secret"`
	TwoFAURL      string `json:"twofa_url"`
	ClearPassword bool   `json:"clear_password"`
	ClearTOTP     bool   `json:"clear_totp"`
	ClearTwoFAURL bool   `json:"clear_twofa_url"`
}

type codexLoginBatchMatchedItem struct {
	Line     int    `json:"line"`
	Email    string `json:"email"`
	AuthName string `json:"auth_name"`
}

type codexLoginBatchUnmatchedItem struct {
	Line  int    `json:"line"`
	Email string `json:"email"`
}

type codexLoginBatchAmbiguousItem struct {
	Line      int      `json:"line"`
	Email     string   `json:"email"`
	AuthNames []string `json:"auth_names"`
}

type codexLoginBatchInvalidItem struct {
	Line   int    `json:"line"`
	Reason string `json:"reason"`
}

type codexLoginBatchResult struct {
	SavedCount int                            `json:"saved_count"`
	Matched    []codexLoginBatchMatchedItem   `json:"matched"`
	Unmatched  []codexLoginBatchUnmatchedItem `json:"unmatched"`
	Ambiguous  []codexLoginBatchAmbiguousItem `json:"ambiguous"`
	Invalid    []codexLoginBatchInvalidItem   `json:"invalid"`
}

func loginVaultKey() ([]byte, bool) {
	raw := strings.TrimSpace(os.Getenv(loginVaultEnvKey))
	if len(raw) < loginVaultMinKeyLen {
		return nil, false
	}
	sum := sha256.Sum256([]byte("cpa-helper:codex-login-vault:v1:" + raw))
	return sum[:], true
}

func loginVaultAAD(authName string) []byte {
	return []byte("codex_login_credential:" + authName)
}

func encryptCodexLoginSecret(key []byte, authName string, secret codexLoginSecret) (string, error) {
	if len(key) != 32 {
		return "", errors.New("加密密钥长度无效")
	}
	plaintext, err := json.Marshal(secret)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, plaintext, loginVaultAAD(authName))
	return loginVaultCipherPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

func decryptCodexLoginSecret(key []byte, authName, encoded string) (codexLoginSecret, error) {
	var out codexLoginSecret
	if len(key) != 32 {
		return out, errors.New("加密密钥长度无效")
	}
	if !strings.HasPrefix(encoded, loginVaultCipherPrefix) {
		return out, errors.New("密文格式不受支持")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, loginVaultCipherPrefix))
	if err != nil {
		return out, errors.New("密文编码无效")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return out, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return out, err
	}
	nonceSize := gcm.NonceSize()
	if len(raw) < nonceSize {
		return out, errors.New("密文数据不完整")
	}
	plaintext, err := gcm.Open(nil, raw[:nonceSize], raw[nonceSize:], loginVaultAAD(authName))
	if err != nil {
		return out, errors.New("无法解密登录凭据")
	}
	if err := json.Unmarshal(plaintext, &out); err != nil {
		return out, errors.New("登录凭据内容损坏")
	}
	return out, nil
}

func normalizeTOTPSecret(raw string) (string, []byte, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", nil, errors.New("2FA 密钥为空")
	}
	if strings.HasPrefix(strings.ToLower(text), "otpauth://") {
		parsed, err := url.Parse(text)
		if err != nil || !strings.EqualFold(parsed.Scheme, "otpauth") {
			return "", nil, errors.New("otpauth 链接格式无效")
		}
		text = strings.TrimSpace(parsed.Query().Get("secret"))
		if text == "" {
			return "", nil, errors.New("otpauth 链接缺少 secret 参数")
		}
	}
	clean := strings.ReplaceAll(text, " ", "")
	clean = strings.ReplaceAll(clean, "\t", "")
	clean = strings.ReplaceAll(clean, "-", "")
	clean = strings.ToUpper(clean)
	clean = strings.TrimRight(clean, "=")
	if clean == "" {
		return "", nil, errors.New("2FA 密钥为空")
	}
	padding := (8 - len(clean)%8) % 8
	decoded, err := base32.StdEncoding.DecodeString(clean + strings.Repeat("=", padding))
	if err != nil || len(decoded) == 0 {
		return "", nil, errors.New("2FA 密钥不是有效的 Base32 格式")
	}
	return clean, decoded, nil
}

func generateTOTP(secret []byte, at time.Time) codexTOTPView {
	unixSec := at.Unix()
	step := unixSec / totpPeriodSeconds
	counter := uint64(step)
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], counter)
	mac := hmac.New(sha1.New, secret)
	_, _ = mac.Write(buf[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	truncated := (uint32(sum[offset])&0x7f)<<24 |
		(uint32(sum[offset+1])&0xff)<<16 |
		(uint32(sum[offset+2])&0xff)<<8 |
		(uint32(sum[offset+3]) & 0xff)
	code := truncated % 1_000_000
	rem := totpPeriodSeconds - int(unixSec%totpPeriodSeconds)
	if unixSec < 0 {
		rem = totpPeriodSeconds
	}
	return codexTOTPView{
		Code:             fmt.Sprintf("%06d", code),
		Period:           totpPeriodSeconds,
		RemainingSeconds: rem,
		ExpiresAt:        (step + 1) * totpPeriodSeconds * 1000,
	}
}

func normalizeTwoFAURL(raw string) (string, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", nil
	}
	if len(text) > loginVaultMaxURLLen {
		return "", errors.New("在线 2FA 网址过长")
	}
	for _, r := range text {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("在线 2FA 网址包含无效字符")
		}
	}
	parsed, err := url.Parse(text)
	if err != nil || parsed.Host == "" || (!strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https")) {
		return "", errors.New("在线 2FA 网址必须以 http:// 或 https:// 开头")
	}
	return text, nil
}

func parseCodexLoginLine(raw string) (codexLoginSecret, error) {
	line := strings.Trim(raw, "\r\n")
	line = strings.TrimSpace(line)
	if line == "" {
		return codexLoginSecret{}, errors.New("凭据行为空")
	}
	parts := strings.Split(line, "----")
	if len(parts) < 2 || len(parts) > 3 {
		return codexLoginSecret{}, errors.New("格式应为 账号----密码 或 账号----密码----2FA")
	}
	email := strings.TrimSpace(parts[0])
	password := parts[1]
	if email == "" {
		return codexLoginSecret{}, errors.New("账号邮箱不能为空")
	}
	if password == "" {
		return codexLoginSecret{}, errors.New("密码不能为空")
	}
	secret := codexLoginSecret{
		Email:    email,
		Password: password,
	}
	if len(parts) == 3 {
		rawThird := strings.TrimSpace(parts[2])
		if rawThird != "" {
			lower := strings.ToLower(rawThird)
			if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
				normalizedURL, err := normalizeTwoFAURL(rawThird)
				if err != nil {
					return codexLoginSecret{}, err
				}
				secret.TwoFAURL = normalizedURL
			} else {
				normalized, _, err := normalizeTOTPSecret(rawThird)
				if err != nil {
					return codexLoginSecret{}, err
				}
				secret.TOTPSecret = normalized
			}
		}
	}
	return secret, nil
}

func maskLoginEmail(email string) string {
	trimmed := strings.TrimSpace(email)
	if trimmed == "" {
		return ""
	}
	at := strings.IndexByte(trimmed, '@')
	if at <= 0 {
		if len(trimmed) <= 2 {
			return "***"
		}
		return trimmed[:1] + "***"
	}
	local := trimmed[:at]
	domain := trimmed[at:]
	if len(local) <= 1 {
		return local + "***" + domain
	}
	return local[:1] + "***" + domain
}

func (a *App) loadCodexLoginCredentialRow(ctx context.Context, authName string) (*codexLoginCredentialRow, error) {
	var row codexLoginCredentialRow
	var hasPassword, hasTOTP int
	err := a.db.QueryRowContext(ctx, `
		SELECT auth_name, email_masked, has_password, has_totp, ciphertext, updated_at
		FROM codex_login_credentials
		WHERE auth_name = ?
	`, authName).Scan(&row.AuthName, &row.EmailMasked, &hasPassword, &hasTOTP, &row.Ciphertext, &row.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	row.HasPassword = hasPassword != 0
	row.HasTOTP = hasTOTP != 0
	return &row, nil
}

func (a *App) saveCodexLoginCredentialRow(ctx context.Context, key []byte, authName string, secret codexLoginSecret) (*codexLoginCredentialRow, error) {
	ciphertext, err := encryptCodexLoginSecret(key, authName, secret)
	if err != nil {
		return nil, err
	}
	hasPassword := 0
	if secret.Password != "" {
		hasPassword = 1
	}
	hasTOTP := 0
	if secret.TOTPSecret != "" {
		hasTOTP = 1
	}
	masked := maskLoginEmail(secret.Email)
	now := time.Now().UnixMilli()
	_, err = a.db.ExecContext(ctx, `
		INSERT INTO codex_login_credentials (auth_name, email_masked, has_password, has_totp, ciphertext, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(auth_name) DO UPDATE SET
			email_masked = excluded.email_masked,
			has_password = excluded.has_password,
			has_totp = excluded.has_totp,
			ciphertext = excluded.ciphertext,
			updated_at = excluded.updated_at
	`, authName, masked, hasPassword, hasTOTP, ciphertext, now)
	if err != nil {
		return nil, err
	}
	return &codexLoginCredentialRow{
		AuthName:    authName,
		EmailMasked: masked,
		HasPassword: hasPassword != 0,
		HasTOTP:     hasTOTP != 0,
		Ciphertext:  ciphertext,
		UpdatedAt:   now,
	}, nil
}

func buildCodexLoginCredentialView(key []byte, vaultConfigured bool, row *codexLoginCredentialRow, now time.Time) codexLoginCredentialView {
	view := codexLoginCredentialView{
		VaultConfigured: vaultConfigured,
	}
	if row == nil {
		return view
	}
	view.Configured = true
	view.EmailMasked = row.EmailMasked
	view.HasPassword = row.HasPassword
	view.HasTOTP = row.HasTOTP
	view.UpdatedAt = row.UpdatedAt
	if !vaultConfigured {
		view.DecryptError = "未配置 " + loginVaultEnvKey + "，无法解密已保存的登录凭据"
		return view
	}
	secret, err := decryptCodexLoginSecret(key, row.AuthName, row.Ciphertext)
	if err != nil {
		view.DecryptError = err.Error()
		return view
	}
	view.Email = secret.Email
	view.HasPassword = secret.Password != ""
	view.HasTOTP = secret.TOTPSecret != ""
	view.TwoFAURL = secret.TwoFAURL
	view.HasTwoFAURL = secret.TwoFAURL != ""
	if secret.TOTPSecret != "" {
		if _, decoded, err := normalizeTOTPSecret(secret.TOTPSecret); err == nil {
			totp := generateTOTP(decoded, now)
			view.TOTP = &totp
		} else {
			view.DecryptError = err.Error()
		}
	}
	return view
}

func (a *App) boundCodexLoginCredentials(ctx context.Context) (map[string]bool, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT auth_name FROM codex_login_credentials`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bound := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if name != "" {
			bound[name] = true
		}
	}
	return bound, rows.Err()
}

func (a *App) handleCodexLoginCredential(w http.ResponseWriter, r *http.Request, rawName string, tail []string) error {
	w.Header().Set("Cache-Control", "no-store")
	name, err := keeperAccountNameFromPath(rawName)
	if err != nil {
		return err
	}
	ctx := r.Context()
	key, vaultConfigured := loginVaultKey()

	if len(tail) == 1 && tail[0] == "password" {
		if err := requireMethod(r, http.MethodPost); err != nil {
			return err
		}
		if !vaultConfigured {
			return validationError("请先在服务端环境变量中配置 " + loginVaultEnvKey + "（至少 16 个字符）")
		}
		row, err := a.loadCodexLoginCredentialRow(ctx, name)
		if err != nil {
			return err
		}
		if row == nil {
			return notFoundError("尚未绑定登录凭据")
		}
		secret, err := decryptCodexLoginSecret(key, name, row.Ciphertext)
		if err != nil {
			return conflictError(err.Error())
		}
		if secret.Password == "" {
			return notFoundError("该凭据未保存密码")
		}
		writeJSON(w, http.StatusOK, map[string]string{"password": secret.Password})
		return nil
	}

	if len(tail) != 0 {
		return notFoundError("未找到操作")
	}

	switch r.Method {
	case http.MethodGet:
		row, err := a.loadCodexLoginCredentialRow(ctx, name)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, buildCodexLoginCredentialView(key, vaultConfigured, row, time.Now()))
		return nil
	case http.MethodPut:
		if !vaultConfigured {
			return validationError("请先在服务端环境变量中配置 " + loginVaultEnvKey + "（至少 16 个字符）")
		}
		var req codexLoginCredentialSaveRequest
		if err := decodeJSON(r, &req); err != nil {
			return validationError("请求体格式无效")
		}
		var secret codexLoginSecret
		if strings.TrimSpace(req.RawLine) != "" {
			parsed, err := parseCodexLoginLine(req.RawLine)
			if err != nil {
				return validationError(err.Error())
			}
			secret = parsed
		} else {
			existingRow, err := a.loadCodexLoginCredentialRow(ctx, name)
			if err != nil {
				return err
			}
			var existing codexLoginSecret
			if existingRow != nil {
				if prev, err := decryptCodexLoginSecret(key, name, existingRow.Ciphertext); err == nil {
					existing = prev
				}
			}
			secret.Email = strings.TrimSpace(req.Email)
			if secret.Email == "" {
				return validationError("账号邮箱不能为空")
			}
			if req.ClearPassword {
				secret.Password = ""
			} else if req.Password != "" {
				secret.Password = req.Password
			} else {
				secret.Password = existing.Password
			}
			if req.ClearTOTP {
				secret.TOTPSecret = ""
			} else if strings.TrimSpace(req.TOTPSecret) != "" {
				normalized, _, err := normalizeTOTPSecret(req.TOTPSecret)
				if err != nil {
					return validationError(err.Error())
				}
				secret.TOTPSecret = normalized
			} else {
				secret.TOTPSecret = existing.TOTPSecret
			}
			if req.ClearTwoFAURL {
				secret.TwoFAURL = ""
			} else if strings.TrimSpace(req.TwoFAURL) != "" {
				normalizedURL, err := normalizeTwoFAURL(req.TwoFAURL)
				if err != nil {
					return validationError(err.Error())
				}
				secret.TwoFAURL = normalizedURL
			} else {
				secret.TwoFAURL = existing.TwoFAURL
			}
		}
		saved, err := a.saveCodexLoginCredentialRow(ctx, key, name, secret)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, buildCodexLoginCredentialView(key, vaultConfigured, saved, time.Now()))
		return nil
	case http.MethodDelete:
		if _, err := a.db.ExecContext(ctx, `DELETE FROM codex_login_credentials WHERE auth_name = ?`, name); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
		return nil
	default:
		return methodNotAllowed()
	}
}

func (a *App) codexEmailLookup(ctx context.Context, cfg AppConfig) (map[string][]string, error) {
	lookup := map[string][]string{}
	add := func(email, name string) {
		normalized := strings.ToLower(strings.TrimSpace(email))
		name = strings.TrimSpace(name)
		if normalized == "" || name == "" {
			return
		}
		for _, existing := range lookup[normalized] {
			if existing == name {
				return
			}
		}
		lookup[normalized] = append(lookup[normalized], name)
	}
	if files, err := a.listKeeperRemoteAuthFiles(ctx, cfg); err == nil {
		for _, item := range files {
			if !keeperIsCodexProvider(keeperCredentialProvider(item)) || keeperBool(item["runtime_only"]) || keeperString(item["account_type"]) == "api_key" {
				continue
			}
			email := keeperFirstString(item["email"], item["account_email"], item["user_email"])
			add(email, keeperString(item["name"]))
		}
		return lookup, nil
	}
	accounts, err := a.listKeeperAccounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, acc := range accounts {
		accountType := ""
		if acc.AccountType != nil {
			accountType = *acc.AccountType
		}
		if acc.Email != nil && !acc.RuntimeOnly && strings.ToLower(strings.TrimSpace(accountType)) != "api_key" {
			add(*acc.Email, acc.Name)
		}
	}
	return lookup, nil
}

func (a *App) handleCodexLoginCredentialBatch(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "no-store")
	if err := requireMethod(r, http.MethodPost); err != nil {
		return err
	}
	key, vaultConfigured := loginVaultKey()
	if !vaultConfigured {
		return validationError("请先在服务端环境变量中配置 " + loginVaultEnvKey + "（至少 16 个字符）")
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := decodeJSON(r, &req); err != nil {
		return validationError("请求体格式无效")
	}
	if len(req.Text) > loginVaultBatchMaxBytes {
		return validationError("导入文本超过 256 KiB 上限")
	}
	ctx := r.Context()
	cfg, err := a.loadConfig(ctx)
	if err != nil {
		return err
	}
	lookup, err := a.codexEmailLookup(ctx, cfg)
	if err != nil {
		return err
	}

	result := codexLoginBatchResult{
		Matched:   []codexLoginBatchMatchedItem{},
		Unmatched: []codexLoginBatchUnmatchedItem{},
		Ambiguous: []codexLoginBatchAmbiguousItem{},
		Invalid:   []codexLoginBatchInvalidItem{},
	}

	lines := strings.Split(strings.ReplaceAll(req.Text, "\r\n", "\n"), "\n")
	processed := 0
	for idx, rawLine := range lines {
		lineNo := idx + 1
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		processed++
		if processed > loginVaultBatchMaxLines {
			return validationError(fmt.Sprintf("单次最多导入 %d 条有效行", loginVaultBatchMaxLines))
		}
		secret, err := parseCodexLoginLine(rawLine)
		if err != nil {
			result.Invalid = append(result.Invalid, codexLoginBatchInvalidItem{
				Line:   lineNo,
				Reason: err.Error(),
			})
			continue
		}
		matches := lookup[strings.ToLower(strings.TrimSpace(secret.Email))]
		switch len(matches) {
		case 0:
			result.Unmatched = append(result.Unmatched, codexLoginBatchUnmatchedItem{
				Line:  lineNo,
				Email: secret.Email,
			})
		case 1:
			if _, err := a.saveCodexLoginCredentialRow(ctx, key, matches[0], secret); err != nil {
				return err
			}
			result.SavedCount++
			result.Matched = append(result.Matched, codexLoginBatchMatchedItem{
				Line:     lineNo,
				Email:    secret.Email,
				AuthName: matches[0],
			})
		default:
			result.Ambiguous = append(result.Ambiguous, codexLoginBatchAmbiguousItem{
				Line:      lineNo,
				Email:     secret.Email,
				AuthNames: matches,
			})
		}
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}
