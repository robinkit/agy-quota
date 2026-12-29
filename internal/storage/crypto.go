package storage

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
)

// carpoolAlphabet 为 32 个无歧义大写 Base32 字符（剔除 0/O/1/I 防输错）。
const carpoolAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// HashSecret 返回明文秘密的 SHA-256 小写十六进制摘要。
func HashSecret(plain string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(plain)))
	return hex.EncodeToString(sum[:])
}

// HashToken 兼容旧命名，返回明文凭据的 SHA-256 摘要。
func HashToken(plain string) string {
	return HashSecret(plain)
}

// ConstantTimeHashEqual 以恒定时间比较两个十六进制哈希串，防止时序侧信道攻击。
func ConstantTimeHashEqual(hashA, hashB string) bool {
	a := strings.TrimSpace(hashA)
	b := strings.TrimSpace(hashB)
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// TokenDisplayPrefix 返回脱敏后的凭据前缀用于界面辨识。
func TokenDisplayPrefix(plain string) string {
	p := strings.TrimSpace(plain)
	if len(p) <= 12 {
		return p + "..."
	}
	return p[:12] + "..."
}

// GenerateSecretToken 生成高强度随机凭据（32 字节 = 256 bit 熵 -> 64 位 hex）。
func GenerateSecretToken(prefix string) (plain, hash, displayPrefix string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", "", err
	}
	plain = prefix + hex.EncodeToString(buf)
	return plain, HashSecret(plain), TokenDisplayPrefix(plain), nil
}

// GenerateCarpoolCode 生成高熵拼车码（AGY-XXXX-XXXX-XXXX，12 位无歧义 Base32 = 60 bit 熵）。
func GenerateCarpoolCode() (plain, hash, hint string, err error) {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", "", "", err
	}
	chars := make([]byte, 12)
	// 256 是 32 的精确整数倍，取低 5 位无任何模偏差。
	for i, b := range buf {
		chars[i] = carpoolAlphabet[b&0x1F]
	}
	plain = "AGY-" + string(chars[0:4]) + "-" + string(chars[4:8]) + "-" + string(chars[8:12])
	return plain, HashSecret(plain), CarpoolCodeHint(plain), nil
}

// NormalizeCarpoolCode 归一化用户输入的拼车码（去空白、去连字符、转大写，并补全为 AGY-XXXX-XXXX-XXXX）。
func NormalizeCarpoolCode(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(raw)) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	clean := b.String()
	if strings.HasPrefix(clean, "AGY") && len(clean) == 15 {
		body := clean[3:]
		return "AGY-" + body[0:4] + "-" + body[4:8] + "-" + body[8:12]
	}
	if len(clean) == 12 {
		return "AGY-" + clean[0:4] + "-" + clean[4:8] + "-" + clean[8:12]
	}
	return strings.ToUpper(strings.TrimSpace(raw))
}

// ValidateCarpoolCodeFormat 校验归一化后的拼车码是否符合 AGY-XXXX-XXXX-XXXX 格式及无歧义字符集。
func ValidateCarpoolCodeFormat(normalized string) error {
	parts := strings.Split(normalized, "-")
	if len(parts) != 4 || parts[0] != "AGY" {
		return errors.New("拼车码格式无效，应为 AGY-XXXX-XXXX-XXXX")
	}
	for i := 1; i <= 3; i++ {
		if len(parts[i]) != 4 {
			return errors.New("拼车码格式无效，应为 AGY-XXXX-XXXX-XXXX")
		}
		for j := 0; j < 4; j++ {
			if !strings.ContainsRune(carpoolAlphabet, rune(parts[i][j])) {
				return errors.New("拼车码包含无效字符")
			}
		}
	}
	return nil
}

// CarpoolCodeHint 生成脱敏拼车码提示，仅暴露尾 4 位（如 AGY-****-ABCD）。
func CarpoolCodeHint(normalized string) string {
	n := NormalizeCarpoolCode(normalized)
	if len(n) >= 4 {
		return "AGY-****-" + n[len(n)-4:]
	}
	return "AGY-****"
}

// DeriveCodeEncKey 从外部密钥字符串派生 32 字节 AES-256 加密密钥。
func DeriveCodeEncKey(secret string) []byte {
	sum := sha256.Sum256([]byte("agy-quota:carpool-code:v1:" + strings.TrimSpace(secret)))
	key := make([]byte, len(sum))
	copy(key, sum[:])
	return key
}

// EncryptCarpoolCode 使用 AES-256-GCM 加密归一化拼车码（绑定 codeHash 作为 AAD）。
func EncryptCarpoolCode(key []byte, codeHash, plainCode string) (string, error) {
	if len(key) != 32 {
		return "", errors.New("拼车码加密密钥长度必须为 32 字节")
	}
	norm := NormalizeCarpoolCode(plainCode)
	if err := ValidateCarpoolCodeFormat(norm); err != nil {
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
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	aad := []byte("carpool:" + strings.TrimSpace(codeHash))
	sealed := gcm.Seal(nonce, nonce, []byte(norm), aad)
	return "v1:" + base64.StdEncoding.EncodeToString(sealed), nil
}

// DecryptCarpoolCode 使用 AES-256-GCM 解密拼车码并校验与 codeHash 一致。
func DecryptCarpoolCode(key []byte, codeHash, encoded string) (string, error) {
	if len(key) != 32 {
		return "", errors.New("拼车码加密密钥长度必须为 32 字节")
	}
	if !strings.HasPrefix(encoded, "v1:") {
		return "", errors.New("不支持的拼车码密文格式")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, "v1:"))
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
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("拼车码密文长度无效")
	}
	nonce, ct := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	aad := []byte("carpool:" + strings.TrimSpace(codeHash))
	pt, err := gcm.Open(nil, nonce, ct, aad)
	if err != nil {
		return "", err
	}
	plain := NormalizeCarpoolCode(string(pt))
	if !ConstantTimeHashEqual(HashSecret(plain), codeHash) {
		return "", errors.New("拼车码密文校验失败")
	}
	return plain, nil
}

// MaskBotToken 对 Telegram Bot Token 做脱敏展示（保留前缀与后 4 位，中间替换为 ***）。
func MaskBotToken(token string) string {
	t := strings.TrimSpace(token)
	if t == "" {
		return ""
	}
	if idx := strings.IndexByte(t, ':'); idx > 0 {
		prefix := t[:idx]
		rest := t[idx+1:]
		if len(rest) <= 4 {
			return prefix + ":***"
		}
		return prefix + ":***" + rest[len(rest)-4:]
	}
	if len(t) <= 8 {
		return "***"
	}
	return t[:3] + "***" + t[len(t)-4:]
}

// IsMaskedPlaceholder 判断提交的 token 字符串是否为脱敏占位符（空或含 ***）。
func IsMaskedPlaceholder(val string) bool {
	v := strings.TrimSpace(val)
	return v == "" || strings.Contains(v, "***")
}
