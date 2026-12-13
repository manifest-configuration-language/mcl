package main

import (
	"github.com/manifest-configuration-language/mcl/pkg/mcl"
	"github.com/spf13/cobra"
)

func newExportCommand() *cobra.Command {
	export := &cobra.Command{Use: "export", Short: "Export verified local dependencies"}
	var destination string
	helmfile := &cobra.Command{
		Use: "helmfile <helmfile.yaml>", Short: "Export a static Helmfile and its locked chart archives offline",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return mcl.ExportHelmfile(cmd.Context(), args[0], destination)
		},
	}
	helmfile.Flags().StringVar(&destination, "output-dir", "", "Empty directory for the local Helmfile and charts")
	var chartDir string
	chart := &cobra.Command{
		Use: "chart <chart-directory>", Short: "Export a local Helm chart with verified offline dependencies",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return mcl.ExportChart(cmd.Context(), args[0], chartDir)
		},
	}
	chart.Flags().StringVar(&chartDir, "output-dir", "", "Empty directory for the chart and its locked dependencies")
	export.AddCommand(helmfile, chart)
	return export
}
