package bucket

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/paginate"
	"github.com/team-loco/loco/cmd/internal/sourcebuild"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const defaultLimit = 100

var (
	errLimit      = errors.New("--limit must be at least 1")
	errListBucket = errors.New(
		"name the bucket whose objects to list; loco resource list --type bucket lists the buckets",
	)
)

// entry is one row of a folder: a subfolder, or an object.
type entry struct {
	folder string
	object *resourcev1.BucketObject
}

func newListCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "list <bucket> [folder]",
		Short: "List the objects in one folder of a bucket",
		Long: `List the subfolders and objects in one folder of a bucket, or at its top without a folder.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.`,
		Example: `  loco bucket list uploads
  loco bucket list uploads photos/2026
  loco bucket list uploads photos --limit 1000 -o json`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return errListBucket
			}
			return cobra.MaximumNArgs(2)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit < 1 {
				return errLimit
			}
			folder := ""
			if len(args) == 2 {
				folder = args[1]
			}
			if folder != "" && !strings.HasSuffix(folder, "/") {
				folder += "/"
			}
			return runList(cmd, args[0], folder, limit)
		},
	}
	addTargetFlags(cmd)
	cmd.Flags().IntVarP(&limit, "limit", "n", defaultLimit, "Number of folders and objects to show")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func runList(cmd *cobra.Command, name, folder string, limit int) error {
	t, err := resolveBucket(cmd, name)
	if err != nil {
		return err
	}
	// One entry past the limit tells whether the folder holds more.
	entries, err := paginate.First(limit+1, func(token string) ([]entry, string, error) {
		resp, listErr := t.Clients.Resource.ListBucketObjects(cmd.Context(), &resourcev1.ListBucketObjectsRequest{
			ResourceId: t.bucket.GetId(), EnvironmentId: t.Environment.GetId(), Prefix: folder, PageToken: token,
		})
		if listErr != nil {
			return nil, "", listErr
		}
		page := make([]entry, 0, len(resp.GetFolders())+len(resp.GetObjects()))
		for _, subfolder := range resp.GetFolders() {
			page = append(page, entry{folder: subfolder})
		}
		for _, object := range resp.GetObjects() {
			page = append(page, entry{object: object})
		}
		return page, resp.GetNextPageToken(), nil
	})
	if err != nil {
		return fmt.Errorf("list the objects of %s: %w", name, err)
	}
	more := len(entries) > limit
	entries = entries[:min(limit, len(entries))]

	if err = writeEntries(cmd, name, folder, entries); err != nil || !more {
		return err
	}
	_, err = fmt.Fprintf(cmd.ErrOrStderr(), "Showing the first %d; pass a higher --limit to see more.\n", limit)
	return err
}

func writeEntries(cmd *cobra.Command, name, folder string, entries []entry) error {
	out := cmd.OutOrStdout()
	if cmdutil.JSONOutput(cmd) {
		listed := &resourcev1.ListBucketObjectsResponse{}
		for _, e := range entries {
			if e.object == nil {
				listed.Folders = append(listed.Folders, e.folder)
			} else {
				listed.Objects = append(listed.Objects, e.object)
			}
		}
		return cmdutil.WriteJSON(out, listed)
	}
	if len(entries) == 0 {
		return writeEmpty(out, name, folder)
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSIZE\tMODIFIED")
	for _, e := range entries {
		if e.object == nil {
			fmt.Fprintf(w, "%s\t-\t-\n", printable(e.folder))
			continue
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n",
			printable(e.object.GetKey()),
			sourcebuild.FormatBytes(e.object.GetSizeBytes()),
			e.object.GetLastModified().AsTime().UTC().Format(time.RFC3339),
		)
	}
	return w.Flush()
}

func writeEmpty(out io.Writer, name, folder string) error {
	where := name
	if folder != "" {
		where = fmt.Sprintf("folder %s of %s", printable(folder), name)
	}
	_, err := fmt.Fprintf(out, "No objects in %s.\n", where)
	return err
}
