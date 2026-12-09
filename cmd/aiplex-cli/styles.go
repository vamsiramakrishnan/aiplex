package main

import "github.com/charmbracelet/lipgloss"

var (
	// Status indicators
	passStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("10")).Bold(true)
	failStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("9")).Bold(true)

	// Dim text for secondary info
	dimStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
)

// Styled status indicators
func pass(msg string) string { return passStyle.Render("✓") + " " + msg }
func fail(msg string) string { return failStyle.Render("✗") + " " + msg }
