package sshutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

var defaultIdentityNames = []string{"id_ed25519", "id_rsa"}

type Options struct {
	User     string
	Host     string
	Port     int
	Identity string
}

func BuildClientConfig(opts Options) (*ssh.ClientConfig, error) {
	identities, err := ResolveIdentities(opts.Identity)
	if err != nil {
		return nil, err
	}

	explicit := strings.TrimSpace(opts.Identity) != ""
	var (
		signers []ssh.Signer
		errs    []error
	)
	for _, identity := range identities {
		keyData, err := os.ReadFile(identity)
		if err != nil {
			wrapped := fmt.Errorf("读取密钥文件 %s 失败: %w", identity, err)
			if explicit {
				return nil, wrapped
			}
			errs = append(errs, wrapped)
			continue
		}

		signer, err := ssh.ParsePrivateKey(keyData)
		if err != nil {
			wrapped := fmt.Errorf("解析密钥 %s 失败: %w", identity, err)
			if explicit {
				return nil, wrapped
			}
			errs = append(errs, wrapped)
			continue
		}
		signers = append(signers, signer)
	}
	if len(signers) == 0 {
		if len(errs) == 1 {
			return nil, errs[0]
		}
		return nil, errors.Join(errs...)
	}

	return &ssh.ClientConfig{
		User:            opts.User,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signers...)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         10 * time.Second,
	}, nil
}

func DialOptions(opts Options) (*ssh.Client, error) {
	if opts.Port == 0 {
		opts.Port = 22
	}
	sshCfg, err := BuildClientConfig(opts)
	if err != nil {
		return nil, err
	}

	addr := fmt.Sprintf("%s:%d", opts.Host, opts.Port)
	client, err := ssh.Dial("tcp", addr, sshCfg)
	if err != nil {
		return nil, fmt.Errorf("SSH 连接失败: %w", err)
	}
	return client, nil
}

func ResolveIdentity(path string) (string, error) {
	identities, err := ResolveIdentities(path)
	if err != nil {
		return "", err
	}
	return identities[0], nil
}

func ResolveIdentities(path string) ([]string, error) {
	path = strings.TrimSpace(path)
	if path != "" {
		expanded, err := expandHome(path)
		if err != nil {
			return nil, err
		}
		return []string{expanded}, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("获取 home 目录失败: %w", err)
	}
	candidates := make([]string, 0, len(defaultIdentityNames))
	existing := make([]string, 0, len(defaultIdentityNames))
	for _, name := range defaultIdentityNames {
		candidate := filepath.Join(home, ".ssh", name)
		candidates = append(candidates, candidate)
		if _, err := os.Stat(candidate); err == nil {
			existing = append(existing, candidate)
		}
	}
	if len(existing) == 0 {
		return nil, fmt.Errorf("未找到默认 SSH 私钥（已检查 %s），请通过 -i 指定私钥路径", strings.Join(candidates, ", "))
	}
	return existing, nil
}

func expandHome(path string) (string, error) {
	if path == "~" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("获取 home 目录失败: %w", err)
		}
		return home, nil
	}
	if len(path) >= 2 && path[:2] == "~/" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("获取 home 目录失败: %w", err)
		}
		return filepath.Join(home, path[2:]), nil
	}
	return path, nil
}
