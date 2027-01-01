// Command release builds the four Linux binaries, pinned installer, integrity
// manifest, and detached signatures for both the hub and the agent.
// Run from the repository root. It never uploads or installs a release.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

var (
	tagRE       = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	repoRE      = regexp.MustCompile(`^[a-zA-Z0-9_-]+/[a-zA-Z0-9_-][a-zA-Z0-9._-]*$`)
	baseRE      = regexp.MustCompile(`^https://[a-zA-Z0-9.-]+(:[0-9]+)?(/[a-zA-Z0-9._/~%+-]*)?$`)
	placeholder = regexp.MustCompile(`@[A-Z0-9_]+@`)
)

func main() {
	log.SetFlags(0)
	dir := flag.String("out", "dist", "каталог артефактов")
	version := flag.String("version", "", "версия релиза, например v0.2.0")
	base := flag.String("base", "", "публичный HTTPS-каталог с файлами релиза")
	repo := flag.String("repo", "", "GitHub OWNER/REPO для загрузки файлов тега и проверки обновлений")
	key := flag.String("key", "", "путь к закрытому ключу Ed25519 в формате PKCS#8 PEM")
	proof := flag.String("proof", "", "проверить сборку по подписанному JSON без закрытого ключа")
	proofOut := flag.String("proof-out", "", "сохранить публичные подписи в JSON (требуются -key и -repo)")
	newKey := flag.String("keygen", "", "только создать ключ в новом файле вне каталога релизов")
	flag.Parse()
	if flag.NArg() != 0 {
		log.Fatal("неожиданный позиционный аргумент")
	}
	if *newKey != "" {
		if flag.NFlag() != 1 {
			log.Fatal("используйте -keygen отдельно")
		}
		if err := makeKey(*newKey); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := release(*dir, *version, *base, *repo, *key, *proof, *proofOut); err != nil {
		log.Fatal(err)
	}
}

func makeKey(name string) error {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = pem.Encode(f, &pem.Block{Type: "PRIVATE KEY", Bytes: encoded})
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		log.Print("Ограничьте доступ к файлу ключа через разрешения NTFS. Не публикуйте закрытый ключ.")
	}
	fmt.Println(base64.StdEncoding.EncodeToString(pub))
	return nil
}

func signingKey(path, out string) (ed25519.PrivateKey, error) {
	if path == "" {
		return nil, nil
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > 8192 {
		return nil, errors.New("укажите файл ключа Ed25519 PKCS#8")
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("закройте доступ к файлу ключа для других пользователей (chmod 600)")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if rel, e := filepath.Rel(out, abs); e == nil && filepath.IsLocal(rel) {
		return nil, errors.New("закрытый ключ нельзя размещать в каталоге релизов")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	p, _ := pem.Decode(b)
	if p == nil || p.Type != "PRIVATE KEY" {
		return nil, errors.New("нужен закрытый ключ PKCS#8 в PEM")
	}
	k, err := x509.ParsePKCS8PrivateKey(p.Bytes)
	if err != nil {
		return nil, errors.New("не удалось прочитать закрытый ключ PKCS#8")
	}
	sk, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("поддерживается только Ed25519")
	}
	return sk, nil
}

func validBase(base string) bool {
	if base == "" {
		return true
	}
	if !baseRE.MatchString(base) {
		return false
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || strings.ContainsAny(u.Path, "\r\n\x00") {
		return false
	}
	if p := u.Port(); p != "" {
		n, e := strconv.ParseUint(p, 10, 16)
		if e != nil || n == 0 {
			return false
		}
	}
	return true
}

func checksum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", errors.New("пустой файл релиза")
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func source(tag, base, repo string) (string, error) {
	if !tagRE.MatchString(tag) {
		return "", errors.New("требуется -version vX.Y.Z")
	}
	if repo != "" {
		if !repoRE.MatchString(repo) {
			return "", errors.New("для -repo нужен GitHub OWNER/REPO")
		}
		if base != "" {
			return "", errors.New("выберите один источник: -base или -repo")
		}
		// The installer may have been downloaded via latest. Its checksums
		// apply to a single tag even if another release appears during setup.
		return "https://github.com/" + repo + "/releases/download/" + tag, nil
	}
	if !validBase(base) {
		return "", errors.New("для -base нужен HTTPS-адрес без логина, параметров и якоря")
	}
	return strings.TrimRight(base, "/"), nil
}

// A signed installer pins the update repository and trusted key. --from may
// still point to a local mirror containing the exact signed release files.
func installerDefaults(script, repo string, pub ed25519.PublicKey) (string, error) {
	const anchor = `ZEFIR_REPO=${ZEFIR_REPO:-$repo}`
	if strings.Count(script, "\n"+anchor+"\n") != 1 {
		return "", errors.New("в deploy/install.sh изменилось место настройки ZEFIR_REPO")
	}
	settings := anchor
	if repo != "" {
		settings = `ZEFIR_REPO=${ZEFIR_REPO:-${repo:-` + repo + `}}`
	}
	if pub != nil {
		if repo != "" {
			settings = "ZEFIR_REPO='" + repo + "'"
		}
		settings += "\nZEFIR_PUBLIC_KEY='" + base64.StdEncoding.EncodeToString(pub) + "'"
	}
	return strings.Replace(script, "\n"+anchor+"\n", "\n"+settings+"\n", 1), nil
}

func release(dir, tag, base, repo, keyPath, proofPath, proofOut string) error {
	base, err := source(tag, base, repo)
	if err != nil {
		return err
	}
	if dir == "" {
		return errors.New("укажите каталог релиза")
	}
	if proofPath != "" && (keyPath != "" || proofOut != "") {
		return errors.New("для -proof не задавайте -key и -proof-out")
	}
	if (proofPath != "" || proofOut != "") && repo == "" {
		return errors.New("для публичных подписей требуется -repo OWNER/REPO")
	}
	if proofOut != "" && (keyPath == "" || filepath.Ext(proofOut) != ".json") {
		return errors.New("для -proof-out нужен путь к JSON и ключ -key")
	}
	out, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	tpl, err := os.ReadFile("deploy/install.sh")
	if err != nil {
		return fmt.Errorf("запустите из корня проекта: %w", err)
	}
	script := strings.TrimPrefix(strings.ReplaceAll(string(tpl), "\r\n", "\n"), "\ufeff")
	// Embed the menu at build time. Never source another script from the
	// network or the current working directory of a privileged shell.
	for _, name := range []string{"menu-agent.sh", "menu-panel.sh"} {
		marker := "\n# include: " + name + "\n"
		if strings.Count(script, marker) != 1 {
			return fmt.Errorf("в deploy/install.sh отсутствует или повторяется вставка %s", name)
		}
		part, err := os.ReadFile(filepath.Join("deploy", name))
		if err != nil {
			return err
		}
		body := strings.TrimSpace(strings.ReplaceAll(string(part), "\r\n", "\n"))
		if body == "" {
			return fmt.Errorf("пустой файл %s", name)
		}
		script = strings.Replace(script, marker, "\n"+body+"\n", 1)
	}
	keys := map[string]string{"@BASE_URL@": base, "bundle_version='dev'": "bundle_version='" + tag + "'"}
	if err = os.MkdirAll(out, 0755); err != nil {
		return err
	}
	out, err = filepath.EvalSymlinks(out)
	if err != nil {
		return err
	}
	if src, e := os.Stat("deploy/install.sh"); e == nil {
		if dest, e := os.Stat(filepath.Join(out, "install.sh")); e == nil && os.SameFile(src, dest) {
			return errors.New("выберите каталог, отличный от deploy")
		}
	}
	sk, err := signingKey(keyPath, out)
	if err != nil {
		return err
	}
	proof := releaseProof{Version: tag, Repo: repo, Binaries: make(map[string]binaryProof)}
	if proofPath != "" {
		proof, err = loadProof(proofPath, tag, repo)
		if err != nil {
			return err
		}
	} else if sk != nil {
		proof.PublicKey = sk.Public().(ed25519.PublicKey)
	}
	script, err = installerDefaults(script, repo, proof.PublicKey)
	if err != nil {
		return err
	}
	stage, err := os.MkdirTemp(out, ".build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	var files []string
	sums := map[string]string{}
	add := func(name string) error {
		digest, err := checksum(filepath.Join(stage, name))
		if err != nil {
			return err
		}
		files = append(files, name)
		sums[name] = digest
		return nil
	}
	for _, arch := range []string{"amd64", "arm64"} {
		for _, kind := range []string{"hub", "agent"} {
			name := "zefir-" + kind + "-linux-" + arch
			log.Print("Сборка ", name)
			if proof.PublicKey == nil {
				if _, e := os.Lstat(filepath.Join(out, name+".sig")); !errors.Is(e, os.ErrNotExist) {
					return errors.New("каталог содержит подписи, задайте -key, -proof или отдельный -out")
				}
			}
			flags := "-s -w -X main.version=" + tag + " -X zefir/internal/agent.Version=" + tag
			if proof.PublicKey != nil {
				flags += " -X zefir/internal/agent.PublicKey=" + base64.StdEncoding.EncodeToString(proof.PublicKey)
			}
			cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags", flags, "-o", filepath.Join(stage, name), "./cmd/zefir-"+kind)
			cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0", "GOAMD64=v1", "GOARM64=v8.0")
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
			if err = cmd.Run(); err != nil {
				return err
			}
			if err = add(name); err != nil {
				return err
			}
			keys["@"+strings.ToUpper(kind+"_"+arch)+"@"] = sums[name]
			if proof.PublicKey != nil {
				sig, err := proof.binary(name, sums[name], sk)
				if err != nil {
					return err
				}
				if err = os.WriteFile(filepath.Join(stage, name+".sig"), sig, 0644); err != nil {
					return err
				}
				if err = add(name + ".sig"); err != nil {
					return err
				}
			}
		}
	}
	for k, v := range keys {
		if !strings.Contains(script, k) {
			return fmt.Errorf("в deploy/install.sh отсутствует поле %s", k)
		}
		script = strings.ReplaceAll(script, k, v)
	}
	if placeholder.MatchString(script) {
		return errors.New("в deploy/install.sh остались незаполненные поля")
	}
	if err = os.WriteFile(filepath.Join(stage, "install.sh"), []byte(script), 0755); err != nil {
		return err
	}
	if err = add("install.sh"); err != nil {
		return err
	}
	if proofPath != "" && proof.InstallerSHA256 != sums["install.sh"] {
		return errors.New("контрольная сумма install.sh отличается от подписанной сборки")
	}
	if proofOut != "" {
		proof.InstallerSHA256 = sums["install.sh"]
		if err = proof.save(proofOut, keyPath, sk); err != nil {
			return err
		}
	}
	sorted := append([]string(nil), files...)
	sort.Strings(sorted)
	var manifest strings.Builder
	for _, name := range sorted {
		fmt.Fprintf(&manifest, "%s  %s\n", sums[name], name)
	}
	if err = os.WriteFile(filepath.Join(stage, "SHA256SUMS"), []byte(manifest.String()), 0644); err != nil {
		return err
	}
	for _, name := range append(files, "SHA256SUMS") {
		if err = os.Rename(filepath.Join(stage, name), filepath.Join(out, name)); err != nil {
			return err
		}
	}
	log.Printf("Релиз %s готов в %s", tag, out)
	if proof.PublicKey == nil {
		log.Print("Релиз без подписи. Для обновлений панели и агентов используйте -key или -proof.")
	}
	return nil
}
