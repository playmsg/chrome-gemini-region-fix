package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/klauspost/compress/zstd"
	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
)

const country = "us"

// Keep the decoded seed limit aligned with Chromium's current 50 MiB cap.
const maxSeedSize = 50 << 20

var targetFiles = []string{"Local State", "VariationsSeedV2", "VariationsSafeSeedV2"}
var shell32 = syscall.NewLazyDLL("shell32.dll")
var shellExecuteW = shell32.NewProc("ShellExecuteW")

const repositoryURL = "https://github.com/playmsg/chrome-gemini-region-fix"

type filePlan struct {
	original []byte
	updated  []byte
	details  []string
}

type manifest struct {
	CreatedAt string                   `json:"created_at"`
	Files     map[string]manifestEntry `json:"files"`
}

type manifestEntry struct {
	SHA256 string `json:"sha256"`
	Size   int    `json:"size"`
}

func main() {
	if len(os.Args) == 1 {
		if err := runGUI(); err != nil {
			walk.MsgBox(nil, "Gemini 地区缓存工具", err.Error(), walk.MsgBoxOK|walk.MsgBoxIconError)
		}
		return
	}
	if err := runCLI(); err != nil {
		fmt.Fprintln(os.Stderr, "错误：", err)
		os.Exit(1)
	}
}

func runCLI() error {
	fs := flag.NewFlagSet("GeminiRegionFix", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	userDataArg := fs.String("user-data-dir", "", "Chrome User Data 目录")
	apply := fs.Bool("apply", false, "备份后应用预览中的修改")
	preview := fs.Bool("preview", false, "只预览，不写入（默认行为）")
	restore := fs.String("restore", "", "从指定备份目录恢复")
	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *apply && *preview {
		return errors.New("--apply 不能与 --preview 同时使用")
	}
	userDataDir, err := resolveUserDataDir(*userDataArg)
	if err != nil {
		return err
	}
	if err := ensureChromeClosed(); err != nil {
		return err
	}
	if *restore != "" {
		if *apply || *preview {
			return errors.New("--restore 不能与 --apply 或 --preview 同时使用")
		}
		backupDir, err := filepath.Abs(*restore)
		if err != nil {
			return err
		}
		if info, err := os.Stat(userDataDir); err != nil || !info.IsDir() {
			return fmt.Errorf("Chrome 用户数据目录不存在：%s", userDataDir)
		}
		if err := restoreBackup(userDataDir, backupDir); err != nil {
			return err
		}
		fmt.Println("备份已恢复：", backupDir)
		return nil
	}
	plans, err := makePlan(userDataDir)
	if err != nil {
		return err
	}
	printPlan(plans)
	if len(changedFiles(plans)) == 0 {
		fmt.Println("无需修改。")
		return nil
	}
	if !*apply || *preview {
		fmt.Println("预览模式：没有修改文件。确认后运行时添加 --apply。")
		return nil
	}
	backupDir, err := applyPlan(userDataDir, plans)
	if err != nil {
		return err
	}
	fmt.Printf("已更新 %d 个文件。备份：%s\n", len(changedFiles(plans)), backupDir)
	return nil
}

func runGUI() error {
	defaultDir, err := resolveUserDataDir("")
	if err != nil {
		return err
	}
	var mw *walk.MainWindow
	var userDataEdit *walk.LineEdit
	var output *walk.TextEdit
	var status *walk.Label
	var applyButton *walk.PushButton
	var previewButton *walk.PushButton
	var restoreButton *walk.PushButton
	var browseButton *walk.PushButton
	var plans map[string]filePlan
	var plansPath string
	var busy bool

	setStatus := func(text string) {
		if status != nil {
			_ = status.SetText(text)
		}
	}
	setOutput := func(text string) {
		if output != nil {
			_ = output.SetText(text)
		}
	}
	invalidatePlan := func() {
		plans = nil
		plansPath = ""
		if applyButton != nil {
			applyButton.SetEnabled(false)
		}
	}
	setBusy := func(value bool) {
		busy = value
		if userDataEdit != nil {
			userDataEdit.SetEnabled(!value)
		}
		if browseButton != nil {
			browseButton.SetEnabled(!value)
		}
		if previewButton != nil {
			previewButton.SetEnabled(!value)
		}
		if restoreButton != nil {
			restoreButton.SetEnabled(!value)
		}
		if applyButton != nil {
			applyButton.SetEnabled(!value && plans != nil && len(changedFiles(plans)) > 0)
		}
	}

	window := MainWindow{
		AssignTo: &mw,
		Title:    "Chrome Gemini 地区缓存工具",
		Size:     Size{Width: 780, Height: 620},
		MinSize:  Size{Width: 700, Height: 540},
		Layout:   VBox{Margins: Margins{Left: 16, Top: 14, Right: 16, Bottom: 12}, Spacing: 8},
		Children: []Widget{
			Label{Text: "Chrome Gemini 地区缓存工具", Font: Font{PointSize: 14, Bold: true}},
			Label{Text: "适用情形：Chrome 侧栏提示“无法使用 Chrome 中的 Gemini”"},
			Label{Text: "并显示“Chrome 中的 Gemini 正在向更多地区开放，但尚未覆盖所有地区”。"},
			Label{Text: "尤其是 Gemini 网页版仍可使用、只有 Chrome 侧栏受影响时。"},
			Label{Text: "本工具尝试修复本机缓存地区信息；不保证能改变服务端资格。请先退出 Chrome。"},
			Label{Text: "Chrome 用户数据目录"},
			Composite{Layout: HBox{Spacing: 6}, Children: []Widget{
				LineEdit{AssignTo: &userDataEdit, Text: defaultDir, StretchFactor: 1, OnTextChanged: func() { invalidatePlan() }},
				PushButton{AssignTo: &browseButton, Text: "浏览…", OnClicked: func() {
					dlg := walk.FileDialog{Title: "选择 Chrome User Data 文件夹", InitialDirPath: userDataEdit.Text()}
					accepted, dlgErr := dlg.ShowBrowseFolder(mw)
					if dlgErr != nil {
						setStatus("选择目录失败：" + dlgErr.Error())
					} else if accepted {
						_ = userDataEdit.SetText(dlg.FilePath)
					}
				}},
			}},
			Label{Text: "预览与操作结果"},
			TextEdit{AssignTo: &output, ReadOnly: true, VScroll: true, MinSize: Size{Width: 640, Height: 240}, Text: "点击“预览”读取并检查 Local State 与 Variations seed。预览不会写入文件。\r\n\r\n应用前会再次要求确认，并先创建带 SHA-256 校验的备份。"},
			Composite{Layout: HBox{Spacing: 8}, Children: []Widget{
				PushButton{AssignTo: &previewButton, Text: "预览", OnClicked: func() {
					invalidatePlan()
					currentPath := strings.TrimSpace(userDataEdit.Text())
					setBusy(true)
					setStatus("正在后台检查 Chrome 状态并读取缓存…")
					go func() {
						checkErr := ensureChromeClosed()
						var newPlans map[string]filePlan
						var planErr error
						if checkErr == nil {
							newPlans, planErr = makePlan(currentPath)
						}
						mw.Synchronize(func() {
							setBusy(false)
							if checkErr != nil {
								setOutput(checkErr.Error())
								setStatus("检查失败；关闭 Chrome 后重试。")
								return
							}
							if planErr != nil {
								setOutput("预览失败：\r\n" + planErr.Error())
								setStatus("预览失败；文件没有修改。")
								return
							}
							plans, plansPath = newPlans, currentPath
							setOutput(formatPlan(plans))
							if len(changedFiles(plans)) == 0 {
								setStatus("检查完成：当前无需修改。")
								return
							}
							applyButton.SetEnabled(true)
							setStatus("检查完成：上方列出了待修改内容。")
						})
					}()
				}},
				PushButton{AssignTo: &applyButton, Text: "确认应用", Enabled: false, OnClicked: func() {
					if plans == nil || plansPath != strings.TrimSpace(userDataEdit.Text()) {
						setStatus("请先对当前目录执行预览。")
						return
					}
					path := plansPath
					setBusy(true)
					setStatus("正在后台重新检查文件…")
					go func() {
						checkErr := ensureChromeClosed()
						var freshPlans map[string]filePlan
						var planErr error
						if checkErr == nil {
							freshPlans, planErr = makePlan(path)
						}
						mw.Synchronize(func() {
							if checkErr != nil {
								setBusy(false)
								setOutput(checkErr.Error())
								setStatus("检查失败；关闭 Chrome 后重试。")
								return
							}
							if planErr != nil {
								setBusy(false)
								setOutput("应用前重新检查失败：\r\n" + planErr.Error())
								setStatus("文件没有修改。")
								return
							}
							setOutput(formatPlan(freshPlans))
							if len(changedFiles(freshPlans)) == 0 {
								invalidatePlan()
								setBusy(false)
								setStatus("数据已经符合目标值，无需修改。")
								return
							}
							message := formatPlan(freshPlans) + "\r\n将先备份再写入上述文件。是否继续？"
							if walk.MsgBox(mw, "确认应用修改", message, walk.MsgBoxYesNo|walk.MsgBoxIconWarning|walk.MsgBoxDefButton2) != walk.DlgCmdYes {
								setBusy(false)
								setStatus("已取消；文件没有修改。")
								return
							}
							setStatus("正在创建备份并写入文件…")
							go func() {
								backupDir, applyErr := applyPlan(path, freshPlans)
								mw.Synchronize(func() {
									setBusy(false)
									if applyErr != nil {
										setOutput("应用失败：\r\n" + applyErr.Error())
										setStatus("应用失败；如已写入部分文件，可使用备份恢复。")
										return
									}
									invalidatePlan()
									setOutput(formatPlan(freshPlans) + "\r\n已应用修改。\r\n备份位置：\r\n" + backupDir)
									setStatus("完成：重新启动 Chrome 后检查 Gemini 侧边栏。")
								})
							}()
						})
					}()
				}},
				PushButton{AssignTo: &restoreButton, Text: "恢复最近备份", OnClicked: func() {
					path := strings.TrimSpace(userDataEdit.Text())
					setBusy(true)
					setStatus("正在查找最近备份…")
					go func() {
						checkErr := ensureChromeClosed()
						var backupDir string
						var backupErr error
						if checkErr == nil {
							backupDir, backupErr = findLatestBackup(path)
						}
						mw.Synchronize(func() {
							if checkErr != nil {
								setBusy(false)
								setOutput(checkErr.Error())
								setStatus("检查失败；关闭 Chrome 后重试。")
								return
							}
							if backupErr != nil {
								setBusy(false)
								setOutput(backupErr.Error())
								setStatus("没有可恢复的备份。")
								return
							}
							message := "将从以下备份恢复工具管理的文件：\r\n" + backupDir + "\r\n\r\n是否继续？"
							if walk.MsgBox(mw, "确认恢复", message, walk.MsgBoxYesNo|walk.MsgBoxIconWarning|walk.MsgBoxDefButton2) != walk.DlgCmdYes {
								setBusy(false)
								setStatus("已取消；文件没有修改。")
								return
							}
							setStatus("正在校验备份并恢复文件…")
							go func() {
								restoreErr := restoreBackup(path, backupDir)
								mw.Synchronize(func() {
									setBusy(false)
									if restoreErr != nil {
										setOutput("恢复失败：\r\n" + restoreErr.Error())
										setStatus("恢复失败。")
										return
									}
									invalidatePlan()
									setOutput("已恢复文件：\r\n" + backupDir)
									setStatus("恢复完成。")
								})
							}()
						})
					}()
				}},
			}},
			Label{AssignTo: &status, Text: "就绪。默认目录为 Chrome Stable 用户数据目录。"},
			Label{Text: "工具只修改本机缓存，不会改变 IP、Google 账号地区或服务端资格。"},
			LinkLabel{Text: `<a href="` + repositoryURL + `">项目主页：GitHub</a>`, OnLinkActivated: func(_ *walk.LinkLabelLink) {
				if err := openRepository(); err != nil {
					walk.MsgBox(mw, "打开项目主页失败", err.Error(), walk.MsgBoxOK|walk.MsgBoxIconError)
				}
			}},
		},
	}
	if err := window.Create(); err != nil {
		return err
	}
	mw.Closing().Attach(func(canceled *bool, _ walk.CloseReason) {
		if busy {
			*canceled = true
			setStatus("操作完成后即可关闭窗口。")
		}
	})
	mw.Run()
	return nil
}

func openRepository() error {
	verb, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	url, err := syscall.UTF16PtrFromString(repositoryURL)
	if err != nil {
		return err
	}
	result, _, callErr := shellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(url)), 0, 0, 1)
	if result <= 32 {
		return fmt.Errorf("Windows 无法打开项目主页：%v", callErr)
	}
	return nil
}

func resolveUserDataDir(value string) (string, error) {
	if value != "" {
		p, err := filepath.Abs(value)
		if err != nil {
			return "", err
		}
		return p, nil
	}
	localAppData := os.Getenv("LOCALAPPDATA")
	if localAppData == "" {
		return "", errors.New("LOCALAPPDATA 未设置；请通过 --user-data-dir 指定 Chrome 用户数据目录")
	}
	return filepath.Join(localAppData, "Google", "Chrome", "User Data"), nil
}

func ensureChromeClosed() error {
	cmd := exec.Command("tasklist", "/FI", "IMAGENAME eq chrome.exe", "/FO", "CSV", "/NH")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("无法确认 Chrome 是否已关闭：%w", err)
	}
	if strings.Contains(strings.ToLower(string(out)), "chrome.exe") {
		return errors.New("检测到 Chrome 仍在运行。请退出所有 Chrome 窗口后重试")
	}
	return nil
}

func makePlan(userDataDir string) (map[string]filePlan, error) {
	info, err := os.Stat(userDataDir)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("Chrome 用户数据目录不存在：%s", userDataDir)
	}
	versionBytes, err := os.ReadFile(filepath.Join(userDataDir, "Last Version"))
	if err != nil {
		return nil, fmt.Errorf("读取 Chrome 版本失败：%w", err)
	}
	version := strings.TrimSpace(string(versionBytes))
	if version == "" {
		return nil, errors.New("Chrome Last Version 文件为空")
	}
	plans := make(map[string]filePlan)
	localPath := filepath.Join(userDataDir, "Local State")
	localData, err := os.ReadFile(localPath)
	if err != nil {
		return nil, fmt.Errorf("读取 Local State 失败：%w", err)
	}
	localUpdated, details, err := patchLocalState(localData, version)
	if err != nil {
		return nil, fmt.Errorf("解析 Local State 失败：%w", err)
	}
	plans["Local State"] = filePlan{original: localData, updated: localUpdated, details: details}

	for _, name := range targetFiles[1:] {
		data, err := os.ReadFile(filepath.Join(userDataDir, name))
		if errors.Is(err, os.ErrNotExist) {
			plans[name] = filePlan{details: []string{"文件不存在，跳过"}}
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("读取 %s 失败：%w", name, err)
		}
		updated, details, err := patchStoredSeed(data)
		if err != nil {
			return nil, fmt.Errorf("处理 %s 失败：%w", name, err)
		}
		plans[name] = filePlan{original: data, updated: updated, details: details}
	}
	return plans, nil
}

func patchLocalState(data []byte, version string) ([]byte, []string, error) {
	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, nil, err
	}
	if state == nil {
		return nil, nil, errors.New("JSON 根节点不是对象")
	}
	details := []string{}
	eligible := setGlicEligible(state)
	if eligible > 0 {
		details = append(details, fmt.Sprintf("将 %d 个 is_glic_eligible 值设为 true", eligible))
	}
	if state["variations_country"] != country {
		state["variations_country"] = country
		details = append(details, "将 variations_country 设为 us")
	}
	permanent, ok := state["variations_permanent_consistency_country"].([]any)
	if !ok || len(permanent) < 2 {
		state["variations_permanent_consistency_country"] = []any{version, country}
		details = append(details, "将 permanent consistency country 设为 us")
	} else if permanent[0] != version || permanent[1] != country {
		permanent[0], permanent[1] = version, country
		details = append(details, "将 permanent consistency country 设为 us")
	}
	if len(details) == 0 {
		return data, details, nil
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return nil, nil, err
	}
	return append(encoded, '\n'), details, nil
}

func setGlicEligible(value any) int {
	count := 0
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			if key == "is_glic_eligible" && child != true {
				v[key] = true
				count++
			} else {
				count += setGlicEligible(child)
			}
		}
	case []any:
		for _, child := range v {
			count += setGlicEligible(child)
		}
	}
	return count
}

func readVarint(data []byte, offset int) (uint64, int, error) {
	var value uint64
	for i := 0; i < 10; i++ {
		if offset >= len(data) {
			return 0, offset, errors.New("protobuf varint 截断")
		}
		b := data[offset]
		offset++
		if i == 9 && b > 1 {
			return 0, offset, errors.New("protobuf varint 溢出")
		}
		value |= uint64(b&0x7f) << (7 * i)
		if b < 0x80 {
			return value, offset, nil
		}
	}
	return 0, offset, errors.New("protobuf varint 超过 10 字节")
}

func appendVarint(dst []byte, value uint64) []byte {
	for value >= 0x80 {
		dst = append(dst, byte(value)|0x80)
		value >>= 7
	}
	return append(dst, byte(value))
}

func patchStoredSeed(data []byte) ([]byte, []string, error) {
	decoder, err := zstd.NewReader(bytes.NewReader(data), zstd.WithDecoderMaxMemory(maxSeedSize))
	if err != nil {
		return nil, nil, err
	}
	defer decoder.Close()
	raw, err := io.ReadAll(io.LimitReader(decoder, maxSeedSize+1))
	if err != nil {
		return nil, nil, fmt.Errorf("Zstandard 解压失败：%w", err)
	}
	if len(raw) > maxSeedSize {
		return nil, nil, fmt.Errorf("解压后的 seed 超过 %d MiB 安全上限", maxSeedSize>>20)
	}
	out := make([]byte, 0, len(raw))
	counts := map[uint64]int{6: 0, 7: 0}
	foundCountryField := false
	for offset := 0; offset < len(raw); {
		start := offset
		tag, next, err := readVarint(raw, offset)
		if err != nil {
			return nil, nil, err
		}
		offset = next
		field, wire := tag>>3, tag&7
		if field == 0 {
			return nil, nil, errors.New("protobuf 字段编号 0 无效")
		}
		switch wire {
		case 0:
			_, offset, err = readVarint(raw, offset)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, raw[start:offset]...)
		case 1:
			offset += 8
			if offset > len(raw) {
				return nil, nil, errors.New("protobuf fixed64 字段截断")
			}
			out = append(out, raw[start:offset]...)
		case 2:
			size, valueStart, err := readVarint(raw, offset)
			if err != nil {
				return nil, nil, err
			}
			if size > uint64(len(raw)-valueStart) {
				return nil, nil, errors.New("protobuf 长度字段截断")
			}
			valueEnd := valueStart + int(size)
			if _, ok := counts[field]; ok {
				foundCountryField = true
				if bytes.Equal(raw[valueStart:valueEnd], []byte(country)) {
					out = append(out, raw[start:valueEnd]...)
				} else {
					out = append(out, raw[start:offset]...)
					out = appendVarint(out, uint64(len(country)))
					out = append(out, country...)
					counts[field]++
				}
			} else {
				out = append(out, raw[start:valueEnd]...)
			}
			offset = valueEnd
		case 3:
			end, err := skipGroup(raw, offset, field)
			if err != nil {
				return nil, nil, err
			}
			offset = end
			out = append(out, raw[start:offset]...)
		case 4:
			return nil, nil, errors.New("protobuf 顶层出现意外的 end-group")
		case 5:
			offset += 4
			if offset > len(raw) {
				return nil, nil, errors.New("protobuf fixed32 字段截断")
			}
			out = append(out, raw[start:offset]...)
		default:
			return nil, nil, fmt.Errorf("protobuf wire type %d 无效", wire)
		}
	}
	if counts[6]+counts[7] == 0 {
		if foundCountryField {
			return data, []string{"地区字段已是 us，保持不变"}, nil
		}
		return data, []string{"没有找到已存储的地区字段，保持不变"}, nil
	}
	compressed, err := zstd.NewWriter(nil)
	if err != nil {
		return nil, nil, err
	}
	encoded := compressed.EncodeAll(out, nil)
	compressed.Close()
	checkDecoder, err := zstd.NewReader(nil)
	if err != nil {
		return nil, nil, err
	}
	check, err := checkDecoder.DecodeAll(encoded, nil)
	checkDecoder.Close()
	if err != nil || !bytes.Equal(check, out) {
		return nil, nil, errors.New("seed 压缩后校验失败")
	}
	details := []string{}
	if counts[6] > 0 {
		details = append(details, fmt.Sprintf("将 %d 个 session country 字段设为 us", counts[6]))
	}
	if counts[7] > 0 {
		details = append(details, fmt.Sprintf("将 %d 个 permanent country 字段设为 us", counts[7]))
	}
	return encoded, details, nil
}

func skipGroup(data []byte, offset int, groupField uint64) (int, error) {
	for offset < len(data) {
		tag, next, err := readVarint(data, offset)
		if err != nil {
			return 0, err
		}
		offset = next
		field, wire := tag>>3, tag&7
		switch wire {
		case 0:
			_, offset, err = readVarint(data, offset)
			if err != nil {
				return 0, err
			}
		case 1:
			offset += 8
		case 2:
			size, valueStart, e := readVarint(data, offset)
			if e != nil {
				return 0, e
			}
			if size > uint64(len(data)-valueStart) {
				return 0, errors.New("protobuf group 内长度字段截断")
			}
			offset = valueStart + int(size)
		case 3:
			offset, err = skipGroup(data, offset, field)
			if err != nil {
				return 0, err
			}
		case 4:
			if field != groupField {
				return 0, errors.New("protobuf group 编号不匹配")
			}
			return offset, nil
		case 5:
			offset += 4
		default:
			return 0, errors.New("protobuf group 包含无效 wire type")
		}
		if offset > len(data) {
			return 0, errors.New("protobuf group 字段截断")
		}
	}
	return 0, errors.New("protobuf group 缺少 end-group")
}

func changedFiles(plans map[string]filePlan) []string {
	var names []string
	for name, plan := range plans {
		if len(plan.original) > 0 && !bytes.Equal(plan.original, plan.updated) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func formatPlan(plans map[string]filePlan) string {
	var b strings.Builder
	for _, name := range targetFiles {
		plan, ok := plans[name]
		if !ok {
			continue
		}
		fmt.Fprintf(&b, "%s：", name)
		if len(plan.details) == 0 {
			b.WriteString("已符合目标值")
		} else {
			b.WriteString(strings.Join(plan.details, "；"))
		}
		b.WriteString("\n")
	}
	return b.String()
}

func printPlan(plans map[string]filePlan) { fmt.Print(formatPlan(plans)) }

func applyPlan(userDataDir string, plans map[string]filePlan) (string, error) {
	names := changedFiles(plans)
	if len(names) == 0 {
		return "", nil
	}
	originals := make(map[string][]byte, len(names))
	for _, name := range names {
		originals[name] = plans[name].original
	}
	backupDir, err := makeBackup(userDataDir, originals)
	if err != nil {
		return "", fmt.Errorf("创建备份失败；没有修改原文件：%w", err)
	}
	for _, name := range names {
		if err := atomicWrite(filepath.Join(userDataDir, name), plans[name].updated); err != nil {
			return backupDir, fmt.Errorf("写入 %s 失败。已创建备份：%s。错误：%w", name, backupDir, err)
		}
	}
	return backupDir, nil
}

func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".gemini-region-*.tmp")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer os.Remove(temp)
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	from, err := syscall.UTF16PtrFromString(temp)
	if err != nil {
		return err
	}
	to, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	moveFileEx := kernel32.NewProc("MoveFileExW")
	const moveFileReplaceExisting = 0x1
	const moveFileWriteThrough = 0x8
	r, _, callErr := moveFileEx.Call(uintptr(unsafe.Pointer(from)), uintptr(unsafe.Pointer(to)), moveFileReplaceExisting|moveFileWriteThrough)
	if r == 0 {
		return callErr
	}
	return nil
}

func makeBackup(userDataDir string, originals map[string][]byte) (string, error) {
	backupRoot := filepath.Join(filepath.Dir(userDataDir), "CodexBackups")
	if err := os.MkdirAll(backupRoot, 0700); err != nil {
		return "", err
	}
	stamp := time.Now().Format("20060102-150405")
	backupDir := filepath.Join(backupRoot, "Gemini-region-"+stamp)
	for i := 1; ; i++ {
		if _, err := os.Stat(backupDir); errors.Is(err, os.ErrNotExist) {
			break
		}
		backupDir = filepath.Join(backupRoot, fmt.Sprintf("Gemini-region-%s-%d", stamp, i))
	}
	if err := os.Mkdir(backupDir, 0700); err != nil {
		return "", err
	}
	m := manifest{CreatedAt: time.Now().Format(time.RFC3339), Files: make(map[string]manifestEntry)}
	for name, data := range originals {
		if !isTarget(name) {
			return "", fmt.Errorf("拒绝备份非目标文件：%s", name)
		}
		if err := os.WriteFile(filepath.Join(backupDir, name), data, 0600); err != nil {
			return "", err
		}
		sum := sha256.Sum256(data)
		m.Files[name] = manifestEntry{SHA256: hex.EncodeToString(sum[:]), Size: len(data)}
	}
	encoded, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(backupDir, "manifest.json"), append(encoded, '\n'), 0600); err != nil {
		return "", err
	}
	return backupDir, nil
}

func findLatestBackup(userDataDir string) (string, error) {
	info, err := os.Stat(userDataDir)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("Chrome 用户数据目录不存在：%s", userDataDir)
	}
	root := filepath.Join(filepath.Dir(userDataDir), "CodexBackups")
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return "", errors.New("找不到备份目录")
	}
	if err != nil {
		return "", err
	}
	var candidates []string
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "Gemini-region-") {
			candidates = append(candidates, filepath.Join(root, entry.Name()))
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(candidates)))
	if len(candidates) == 0 {
		return "", errors.New("没有找到可恢复的备份")
	}
	return candidates[0], nil
}

func restoreBackup(userDataDir, backupDir string) error {
	if err := ensureChromeClosed(); err != nil {
		return err
	}
	if info, err := os.Stat(userDataDir); err != nil || !info.IsDir() {
		return fmt.Errorf("Chrome 用户数据目录不存在：%s", userDataDir)
	}
	manifestData, err := os.ReadFile(filepath.Join(backupDir, "manifest.json"))
	if err != nil {
		return fmt.Errorf("读取备份清单失败：%w", err)
	}
	var m manifest
	if err := json.Unmarshal(manifestData, &m); err != nil {
		return fmt.Errorf("备份清单格式无效：%w", err)
	}
	if len(m.Files) == 0 {
		return errors.New("备份清单中没有文件")
	}
	validated := make(map[string][]byte, len(m.Files))
	for name, entry := range m.Files {
		if !isTarget(name) {
			return fmt.Errorf("备份清单包含意外文件：%s", name)
		}
		data, err := os.ReadFile(filepath.Join(backupDir, name))
		if err != nil {
			return fmt.Errorf("备份文件缺失：%s", name)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != entry.SHA256 || len(data) != entry.Size {
			return fmt.Errorf("备份校验失败：%s", name)
		}
		validated[name] = data
	}
	for name, data := range validated {
		if err := atomicWrite(filepath.Join(userDataDir, name), data); err != nil {
			return fmt.Errorf("恢复 %s 失败：%w", name, err)
		}
	}
	return nil
}

func isTarget(name string) bool {
	for _, target := range targetFiles {
		if name == target {
			return true
		}
	}
	return false
}
