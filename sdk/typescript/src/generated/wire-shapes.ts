// Generated from the control-plane schema. Do not edit.
export const wireShapes = {
  "AccessPoint": {
    "properties": {
      "id": {},
      "display_name": {},
      "caller_kinds": {
        "items": {}
      },
      "subjects": {
        "properties": {
          "groups": {
            "items": {
              "properties": {
                "source": {},
                "id": {}
              }
            }
          },
          "principals": {
            "items": {}
          },
          "agents": {
            "items": {}
          },
          "client_registrations": {
            "items": {}
          }
        }
      },
      "models": {
        "items": {
          "properties": {
            "name": {},
            "surface_ref": {},
            "native_model": {},
            "bridge": {},
            "capabilities": {
              "properties": {
                "default_tier": {},
                "input_token_limit": {},
                "output_token_limit": {},
                "thinking_supported": {}
              }
            },
            "backends": {
              "items": {
                "properties": {
                  "surface_ref": {},
                  "native_model": {},
                  "bridge": {},
                  "weight": {},
                  "priority": {}
                }
              }
            },
            "routing": {
              "properties": {
                "strategy": {},
                "retry": {
                  "properties": {
                    "max_attempts": {},
                    "on": {
                      "items": {}
                    },
                    "base_backoff_ms": {},
                    "max_backoff_ms": {},
                    "max_retry_after_ms": {}
                  }
                },
                "fallback": {
                  "properties": {
                    "disabled": {},
                    "on": {
                      "items": {}
                    },
                    "on_quota_denied": {},
                    "on_rate_limited": {}
                  }
                },
                "breaker": {
                  "properties": {
                    "disabled": {},
                    "failure_threshold": {},
                    "open_ms": {}
                  }
                },
                "lowest_cost": {
                  "properties": {
                    "input_weight": {},
                    "output_weight": {},
                    "require_price": {}
                  }
                },
                "affinity": {
                  "properties": {
                    "mode": {},
                    "max_prefix_bytes": {}
                  }
                },
                "deadline_ms": {}
              }
            },
            "cache": {
              "properties": {
                "ttl": {},
                "scope": {},
                "max_entry_bytes": {}
              }
            }
          }
        }
      },
      "tools": {
        "items": {
          "properties": {
            "connection_ref": {},
            "expose": {
              "items": {}
            },
            "rules": {
              "items": {
                "properties": {
                  "id": {},
                  "description": {},
                  "when": {},
                  "effect": {},
                  "message": {}
                }
              }
            }
          }
        }
      },
      "skills": {
        "items": {
          "properties": {
            "instance_ref": {}
          }
        }
      },
      "agents": {
        "items": {
          "properties": {
            "name": {},
            "connection_ref": {}
          }
        }
      },
      "memory_namespaces": {
        "items": {}
      },
      "min_skill_trust_tier": {},
      "min_agent_trust_tier": {},
      "skill_rules": {
        "items": {
          "properties": {
            "id": {},
            "description": {},
            "when": {},
            "effect": {},
            "message": {}
          }
        }
      },
      "agent_rules": {
        "items": {
          "properties": {
            "id": {},
            "description": {},
            "when": {},
            "effect": {},
            "message": {}
          }
        }
      },
      "qos": {
        "properties": {
          "class": {},
          "weight": {},
          "scope": {},
          "limits": {
            "properties": {
              "requests_per_minute": {},
              "tokens_per_minute": {},
              "concurrency": {}
            }
          },
          "budget_refs": {
            "items": {}
          }
        }
      },
      "project": {},
      "labels": {},
      "telemetry_ack_verbs": {
        "items": {}
      },
      "max_telemetry_body_bytes": {},
      "browser_policy": {
        "properties": {
          "allowed_origins": {
            "items": {}
          },
          "allow_credentials": {},
          "max_age_seconds": {}
        }
      }
    }
  },
  "Budget": {
    "properties": {
      "id": {},
      "display_name": {},
      "parent": {},
      "limit": {
        "properties": {
          "unit": {},
          "currency": {},
          "amount": {}
        }
      },
      "window": {
        "properties": {
          "kind": {},
          "unit": {},
          "time_zone": {},
          "hours": {},
          "minutes": {},
          "anchor": {},
          "day_of_month": {},
          "weekday": {},
          "reset_hour": {}
        }
      },
      "windows": {
        "items": {
          "properties": {
            "id": {},
            "limit": {
              "properties": {
                "unit": {},
                "currency": {},
                "amount": {}
              }
            },
            "window": {
              "properties": {
                "kind": {},
                "unit": {},
                "time_zone": {},
                "hours": {},
                "minutes": {},
                "anchor": {},
                "day_of_month": {},
                "weekday": {},
                "reset_hour": {}
              }
            }
          }
        }
      },
      "members": {
        "properties": {
          "groups": {
            "items": {
              "properties": {
                "source": {},
                "id": {}
              }
            }
          },
          "principals": {
            "items": {}
          },
          "agents": {
            "items": {}
          },
          "client_registrations": {
            "items": {}
          },
          "access_points": {
            "items": {}
          },
          "projects": {
            "items": {}
          },
          "providers": {
            "items": {}
          },
          "surfaces": {
            "items": {}
          },
          "models": {
            "items": {}
          },
          "model_prefixes": {
            "items": {}
          }
        }
      },
      "partition": {},
      "override_group": {},
      "counter_scope": {},
      "precedence": {},
      "on_unknown_cost": {},
      "metering_basis": {},
      "include_tool_calls": {},
      "include_agent_calls": {},
      "include_skill_calls": {},
      "thresholds": {
        "items": {}
      },
      "self_service_topup": {},
      "refusal_message": {}
    }
  }
} as const;
