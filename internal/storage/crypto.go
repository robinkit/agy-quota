package storage

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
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
