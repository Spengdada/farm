package hub

import (
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"

	"github.com/spengdada/farm/internal/acl"
)

// randRead 填随机字节，用于 job_id 与 lease 后缀。
func randRead(b []byte) error {
	_, err := rand.Read(b)
	return err
}

func hexOf(b []byte) string { return hex.EncodeToString(b) }

// generateKey 生成 ECDSA P-256 私钥。比 RSA 快两个数量级，
// 握手开销对弱工位更友好。
func generateKey() (crypto.Signer, error) {
	return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
}

// sha256Sum 是 Fingerprint 用的薄封装，隔离 crypto 依赖。
func sha256Sum(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}

// 节点令牌在 nodes.yaml 里是密文存的：配置被复制走不等于令牌泄露。
// 密钥单独放 token.key（0600），和配置分开备份才有意义。

const tokenKeyLen = 32

// LoadOrCreateTokenKey 读取或生成 32 字节 AES 密钥。
func LoadOrCreateTokenKey(path string) ([]byte, error) {
	if b, err := os.ReadFile(path); err == nil {
		if len(b) != tokenKeyLen {
			return nil, fmt.Errorf("hub: %s 长度应为 %d 字节，实际 %d", path, tokenKeyLen, len(b))
		}
		return b, nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	k := make([]byte, tokenKeyLen)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, k, 0o600); err != nil {
		return nil, err
	}
	_ = acl.Harden(path)
	return k, nil
}

// SealToken 用 AES-256-GCM 加密节点令牌，返回 base64（无填充）。
func SealToken(key []byte, token string) (string, error) {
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
	out := gcm.Seal(nonce, nonce, []byte(token), nil)
	return base64.RawStdEncoding.EncodeToString(out), nil
}

// OpenToken 解开 SealToken 的密文。
func OpenToken(key []byte, enc string) (string, error) {
	raw, err := base64.RawStdEncoding.DecodeString(enc)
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
		return "", fmt.Errorf("hub: 令牌密文长度不足")
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
