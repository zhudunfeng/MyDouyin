package huangguo

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// hlsEncryption 是不含密钥内容的不可变分片加密描述。
type hlsEncryption struct {
	keyURL     *url.URL            // 已验证的公开密钥资源地址。
	iv         [aes.BlockSize]byte // 当前分片独立使用的 CBC 初始化向量。
	explicitIV bool                // IV 是否由播放列表明确声明。
}

// hlsKeyRequest 标记播放列表明确声明的密钥请求，认证仍受当前分集的准确来源域约束。
type hlsKeyRequest struct{}

// parseDownloadEncryption 按 UAV 的 identity AES-128 契约校验密钥标签，NONE 清除后续加密。
func parseDownloadEncryption(attrs map[string]string, base *url.URL) (*hlsEncryption, error) {
	method := strings.ToUpper(attrs["METHOD"])
	if method == "NONE" {
		return nil, nil
	}
	if method == "" {
		return nil, failure("HG_DOWNLOAD_KEY_METHOD", "HLS 密钥缺少加密方式")
	}
	if method != "AES-128" || attrs["KEYFORMAT"] != "" && attrs["KEYFORMAT"] != "identity" {
		return nil, failure("HG_DOWNLOAD_ENCRYPTED", "该 HLS 加密类型暂不支持下载，仅支持 identity AES-128")
	}
	if strings.TrimSpace(attrs["URI"]) == "" {
		return nil, failure("HG_DOWNLOAD_KEY_URI", "AES-128 密钥地址缺失")
	}
	keyURL, err := resolveHLSURL(base, attrs["URI"])
	if err != nil {
		return nil, err
	}
	out := &hlsEncryption{keyURL: keyURL}
	if raw, exists := attrs["IV"]; exists {
		if len(raw) < 3 || len(raw) > 34 || !strings.EqualFold(raw[:2], "0x") {
			return nil, failure("HG_DOWNLOAD_IV", "AES-128 初始化向量无效")
		}
		text := raw[2:]
		if len(text)%2 != 0 {
			text = "0" + text
		}
		value, err := hex.DecodeString(text)
		if err != nil {
			return nil, failure("HG_DOWNLOAD_IV", "AES-128 初始化向量无效")
		}
		copy(out.iv[aes.BlockSize-len(value):], value)
		out.explicitIV = true
	}
	return out, nil
}

// downloadHLSKey 沿分集认证快照取得原始 16 字节密钥，仅在本次下载内复用。
func downloadHLSKey(ctx context.Context, client *http.Client, keyURL *url.URL, keys map[string][]byte) ([]byte, error) {
	if key := keys[keyURL.String()]; key != nil {
		return key, nil
	}
	keyCtx := context.WithValue(ctx, hlsKeyRequest{}, true)
	key, _, err := fetchDownloadResource(keyCtx, client, keyURL, aes.BlockSize)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var coded *Error
		if errors.As(err, &coded) && coded.Code == "HG_RESPONSE_LIMIT" {
			return nil, failure("HG_DOWNLOAD_KEY_LENGTH", "AES-128 密钥必须为 16 字节")
		}
		return nil, failure("HG_DOWNLOAD_KEY_FETCH", "获取 AES-128 密钥失败")
	}
	if len(key) != aes.BlockSize {
		return nil, failure("HG_DOWNLOAD_KEY_LENGTH", "AES-128 密钥必须为 16 字节")
	}
	keys[keyURL.String()] = key
	return key, nil
}

// decryptHLSResource 用固定缓冲独立解密一个完整分片，最后一块校验 PKCS7 后才写入。
func decryptHLSResource(ctx context.Context, dst io.Writer, src io.Reader, key []byte, iv [aes.BlockSize]byte) error {
	block, err := aes.NewCipher(key)
	if err != nil {
		return failure("HG_DOWNLOAD_KEY_LENGTH", "AES-128 密钥必须为 16 字节")
	}
	cbc := cipher.NewCBCDecrypter(block, iv[:])
	buffer := make([]byte, 64<<10)
	var tail [aes.BlockSize]byte
	hasTail := false
	var total int64
	// 写入失败不能继续发布当前分集，短写同样视为保存失败。
	write := func(data []byte) error {
		n, err := dst.Write(data)
		if err != nil || n != len(data) {
			return failure("HG_DOWNLOAD_WRITE", "写入解密视频分片失败")
		}
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := io.ReadFull(src, buffer)
		if err := ctx.Err(); err != nil {
			return err
		}
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			return failure("HG_DOWNLOAD_READ", "读取加密视频分片失败")
		}
		total += int64(n)
		if total > maxDownloadResourceBytes {
			return failure("HG_DOWNLOAD_LIMIT", "HLS 分片超过大小限制")
		}
		if n%aes.BlockSize != 0 {
			return failure("HG_DOWNLOAD_CIPHERTEXT", "AES-128 视频分片长度无效")
		}
		if n > 0 {
			cbc.CryptBlocks(buffer[:n], buffer[:n])
			if hasTail {
				if err := write(tail[:]); err != nil {
					return err
				}
			}
			if err := write(buffer[:n-aes.BlockSize]); err != nil {
				return err
			}
			copy(tail[:], buffer[n-aes.BlockSize:n])
			hasTail = true
		}
		if readErr == nil {
			continue
		}
		if !hasTail {
			return failure("HG_DOWNLOAD_CIPHERTEXT", "AES-128 视频分片为空")
		}
		// CBC 必须移除完整且一致的填充，不能把填充残留写入下一分片之前。
		pad := int(tail[aes.BlockSize-1])
		if pad < 1 || pad > aes.BlockSize || !bytes.Equal(tail[aes.BlockSize-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) {
			return failure("HG_DOWNLOAD_PADDING", "AES-128 视频分片解密填充无效")
		}
		return write(tail[:aes.BlockSize-pad])
	}
}
