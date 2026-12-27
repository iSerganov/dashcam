package service

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
)

// launchdPlist is the LaunchDaemon: dashcamd with flags, started at boot and again whenever it
// ends. ProcessType Interactive keeps launchd from slowing dashcamd down, since macOS drops the
// events that it is too slow to read.
func launchdPlist(flags []string) string {
	var args strings.Builder
	for _, a := range append([]string{daemonPath}, flags...) {
		args.WriteString("\t\t<string>")
		_ = xml.EscapeText(&args, []byte(a)) // a strings.Builder never fails
		args.WriteString("</string>\n")
	}
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + Label + `</string>
	<key>ProgramArguments</key>
	<array>
` + args.String() + `	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ProcessType</key>
	<string>Interactive</string>
	<key>ExitTimeOut</key>
	<integer>30</integer>
	<key>StandardErrorPath</key>
	<string>` + logPath + `</string>
</dict>
</plist>
`
}

// installedFlags returns the flags in the installed plist, or none when there is no plist.
func (i *Installer) installedFlags() ([]string, error) {
	f, err := os.Open(i.at(plistPath))
	if errors.Is(err, fs.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	args, err := programArguments(f)
	if err := errors.Join(err, f.Close()); err != nil {
		return nil, fmt.Errorf("read dashcamd's flags in %s: %w; give them after --, or -- alone for none", plistPath, err)
	}
	return args[1:], nil
}

// programArguments reads the ProgramArguments of a plist in XML.
func programArguments(r io.Reader) ([]string, error) {
	d := xml.NewDecoder(r)
	var key string
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return nil, errors.New("it has no ProgramArguments")
		}
		if err != nil {
			return nil, err
		}
		start, ok := tok.(xml.StartElement)
		switch {
		case ok && start.Name.Local == "key":
			if err := d.DecodeElement(&key, &start); err != nil {
				return nil, err
			}
		case ok && start.Name.Local == "array" && key == "ProgramArguments":
			var array struct {
				Strings []string `xml:"string"`
			}
			if err := d.DecodeElement(&array, &start); err != nil {
				return nil, err
			}
			if len(array.Strings) == 0 {
				return nil, errors.New("its ProgramArguments are empty")
			}
			return array.Strings, nil
		}
	}
}
