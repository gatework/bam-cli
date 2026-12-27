package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/muesli/cancelreader"
	"github.com/spf13/cobra"

	ncli "github.com/gatework/netops/v2/cli"
)

const maxInputSize = 8 << 20

// readInput owns opened files but never closes the caller's standard input.
func (o *options) readInput(cmd *cobra.Command, path string) ([]byte, error) {
	var in io.Reader
	switch path {
	case "":
		return nil, invalid("请用 -f 指定文件，- 表示标准输入")
	case "-":
		o.noInput = true
		in = cmd.InOrStdin()
		if file, ok := in.(*os.File); ok && !regularFile(file) {
			reader, err := cancelreader.NewReader(file)
			if err != nil {
				return nil, err
			}
			defer reader.Close()
			stop := context.AfterFunc(cmd.Context(), func() { reader.Cancel() })
			defer stop()
			in = reader
		}
	default:
		f, err := os.Open(path)
		if err != nil {
			return nil, invalid("无法打开输入文件，请检查 -f 指定的路径和权限")
		}
		defer f.Close()
		in = f
	}
	data, err := io.ReadAll(io.LimitReader(in, maxInputSize+1))
	if ctxErr := cmd.Context().Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		return nil, errors.New("输入读取失败")
	}
	if len(data) > maxInputSize {
		return nil, invalid("输入超过 8 MiB，请分批处理")
	}
	return data, nil
}

// Polling readers cannot register regular files on every platform.
func regularFile(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode().IsRegular()
}

func (o *options) readLines(cmd *cobra.Command, path string, each func([]string) error) error {
	data, err := o.readInput(cmd, path)
	if err != nil {
		return err
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	var count, line int
	for scanner.Scan() {
		line++
		content, _, _ := strings.Cut(scanner.Text(), "#")
		fields := strings.Fields(content)
		if len(fields) == 0 {
			continue
		}
		if err := each(fields); err != nil {
			return ncli.WithIssue(usageError{fmt.Errorf("第 %d 行：%w", line, err)}, fmt.Sprintf("file[%d]", line), "invalid_value")
		}
		count++
	}
	if scanner.Err() != nil {
		return invalid(fmt.Sprintf("第 %d 行超过 64 KiB", line+1))
	}
	if count == 0 {
		return invalid("清单为空")
	}
	return nil
}

func (o *options) domainInputs(cmd *cobra.Command, args []string, file string) ([]string, error) {
	if !cmd.Flags().Changed("file") {
		if len(args) == 0 {
			return nil, invalid("请指定域名或使用 -f 读取清单")
		}
		if err := validateLookupNames(args); err != nil {
			return nil, err
		}
		for _, raw := range args {
			if _, err := domain(raw, false); err != nil {
				return nil, err
			}
		}
		return args, nil
	}
	if len(args) > 0 {
		return nil, invalid("直接指定域名与 -f 不能同时使用")
	}
	var names []string
	err := o.readLines(cmd, file, func(fields []string) error {
		if len(fields) != 1 {
			return invalid("每行只允许一个域名")
		}
		if err := validateLookupNames(fields); err != nil {
			return err
		}
		name, err := domain(fields[0], false)
		if err == nil {
			names = append(names, name)
		}
		return err
	})
	return names, err
}

func (o *options) dnsFile(cmd *cobra.Command, file string, args []string, input recordSet) error {
	if len(args) > 0 {
		return invalid("直接指定记录与 -f 不能同时使用")
	}
	if err := checkDNSFlags(cmd, "变更", "offline", "client-matches"); err != nil {
		return err
	}
	var tasks []domainTask
	err := o.readLines(cmd, file, func(fields []string) error {
		if err := validateLookupNames(fields[:1]); err != nil {
			return err
		}
		addresses, target, err := dnsValues(fields[1:])
		if err != nil {
			return err
		}
		name, err := domain(fields[0], true)
		if err != nil {
			return err
		}
		row := input
		row.cname = target
		if _, err := row.validated(name, addresses); err != nil {
			return err
		}
		tasks = append(tasks, domainTask{Action: "record", Name: name, Addresses: addresses, CNAME: target, Replace: row.replace, Override: row.override, External: row.external, TTL: row.ttl, View: o.scope.view, Group: o.scope.group})
		return nil
	})
	if err != nil {
		return err
	}
	return o.runManifest(cmd, tasks)
}
